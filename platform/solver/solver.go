// Package solver 抽象「评测平台确定性解题通道」的最小能力：启动单题环境、
// 关闭单题环境、拉取题单状态。首个实现是 TSecBench；长亭 Cyber Arena 后续
// 实现同一接口，让 server 的 benchmark 调度器不再自己拼 URL、不再自持凭据。
//
// 实现方在构造期注入 baseURL/token/http.Client，调用方只传业务参数。
// 非 2xx 不折叠成 error：平台把并发上限等业务失败写在 4xx 正文里，调用方
// 需要原文判定，当作传输错误吞掉会改变既有调度行为。
package solver

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
)

// Solver 是 benchmark 调度器需要的确定性解题通道。
type Solver interface {
	// Start 幂等启动单题环境；返回的 Body 保留平台原文（超限提示），
	// ContainerAddr 已解析好。
	Start(ctx context.Context, uniqueCode string) (StartResult, error)
	// Close 幂等关闭单题环境，返回平台状态码。
	Close(ctx context.Context, uniqueCode string) (int, error)
	// List 拉取全部题目状态。
	List(ctx context.Context) (ListResult, error)
}

// ChallengeStatus 是平台返回的单题状态；字段名与平台 JSON 对齐，
// 也是 GET /api/tasks/{id}/benchmark/status 下发给前端的形状。
type ChallengeStatus struct {
	UniqueCode       string   `json:"unique_code"`
	Description      string   `json:"description,omitempty"`
	Difficulty       string   `json:"difficulty,omitempty"`
	TotalScore       int      `json:"total_score"`
	FlagCount        int      `json:"flag_count"`
	CorrectFlagCount int      `json:"correct_flag_count"`
	IsCompleted      bool     `json:"is_completed"`
	ContainerStatus  string   `json:"container_status,omitempty"`
	ContainerAddr    []string `json:"container_addr,omitempty"`

	// ActiveWorker 不是平台字段：由后端按当前 running 意图补齐，随状态接口下发。
	ActiveWorker string `json:"active_worker,omitempty"`
}

// UnmarshalJSON 逐字段宽容解析题单项。线上 sidecar 的题单字段类型并不稳定
// （平台文档里 difficulty 可为 null、total_score 与 points 同值），任一字段类型
// 与声明不一致都会让整个题单解析失败（2026-12-13 连通性实测教训），所以这里
// 对 string/int 字段做 null/数字/数字字符串的宽容转换，未知字段照旧忽略。
func (c *ChallengeStatus) UnmarshalJSON(raw []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	c.UniqueCode = flexStr(m["unique_code"])
	c.Description = flexStr(m["description"])
	c.Difficulty = flexDifficulty(m["difficulty"])
	c.TotalScore = int(flexNum(m["total_score"]))
	c.FlagCount = int(flexNum(m["flag_count"]))
	c.CorrectFlagCount = int(flexNum(m["correct_flag_count"]))
	var b bool
	if v, ok := m["is_completed"]; ok {
		json.Unmarshal(v, &b)
	}
	c.IsCompleted = b
	c.ContainerStatus = flexStr(m["container_status"])
	if v, ok := m["container_addr"]; ok && string(v) != "null" {
		var arr []string
		if json.Unmarshal(v, &arr) == nil {
			c.ContainerAddr = arr
		} else {
			var one string
			if json.Unmarshal(v, &one) == nil && one != "" {
				c.ContainerAddr = []string{one}
			}
		}
	}
	c.ActiveWorker = flexStr(m["active_worker"])
	return nil
}

// flexDifficulty 宽容解析 difficulty 字段：除纯字符串/数字外，也支持平台返回的
// JSON 对象形状（如 {"b":0,"a":0,"level":3} → "3"）。
func flexDifficulty(raw json.RawMessage) string {
	if s := flexStr(raw); s != "" {
		return s
	}
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var obj struct {
		Level json.RawMessage `json:"level"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return flexStr(obj.Level)
	}
	return ""
}

// flexStr 宽容解析 JSON 字符串：string、数字都接受；null/缺失/其他类型返回空串。
func flexStr(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return ""
}

// flexNum 宽容解析 JSON 数值：number、数字字符串都接受；null/缺失/其他类型返回 0。
func flexNum(raw json.RawMessage) float64 {
	if len(raw) == 0 || string(raw) == "null" {
		return 0
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return float64(n)
	}
	var f float64
	if json.Unmarshal(raw, &f) == nil {
		return f
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			return float64(n)
		}
	}
	return 0
}

// ChallengeFile 是 files 清单的一项。线上响应形状手册未给（2026-12-13 实测教训：
// 平台字段类型不稳定），字段逐个宽容解析；Path 为空表示该项不可用，调用方跳过。
type ChallengeFile struct {
	Path string `json:"path"`
	Kind string `json:"kind,omitempty"` // statement / handout / 其他展示用
	Name string `json:"name,omitempty"`
	Size int64  `json:"size,omitempty"`
}

// UnmarshalJSON 逐字段宽容解析：string/int 任一方向都吞，未知字段忽略。
func (f *ChallengeFile) UnmarshalJSON(raw []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	f.Path = flexStr(m["path"])
	f.Kind = flexStr(m["kind"])
	f.Name = flexStr(m["name"])
	f.Size = int64(flexNum(m["size"]))
	return nil
}

// parseFileList 兼容裸数组与 {items:[...]} 两种清单形状。
func parseFileList(raw []byte) ([]ChallengeFile, error) {
	var list []ChallengeFile
	if err := json.Unmarshal(raw, &list); err == nil {
		return list, nil
	}
	var wrapped struct {
		Items []ChallengeFile `json:"items"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return nil, err
	}
	return wrapped.Items, nil
}

// StartResult 是一次启动调用的结果。
type StartResult struct {
	StatusCode    int
	Body          []byte
	ContainerAddr []string
}

// ListResult 是一次题单拉取的结果；StatusCode 非 200 时 Challenges 为空。
type ListResult struct {
	StatusCode int
	Challenges []ChallengeStatus
	// Parsed 标记 200 响应的正文解析成功。解析成功的 JSON null 同样是成功：
	// 此时 Challenges 为 nil 且 Parsed 为 true，调用方据此保留「下发 null」
	// 的既有语义；解析失败则 Parsed 为 false、Challenges 也为 nil，调用方
	// 沿用它原来的空列表语义。两者不可只靠 Challenges 区分。
	Parsed bool
}
