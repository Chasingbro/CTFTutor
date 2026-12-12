// Package solver 抽象「评测平台确定性解题通道」的最小能力：启动单题环境、
// 关闭单题环境、拉取题单状态。首个实现是 TSecBench；长亭 Cyber Arena 后续
// 实现同一接口，让 server 的 benchmark 调度器不再自己拼 URL、不再自持凭据。
//
// 实现方在构造期注入 baseURL/token/http.Client，调用方只传业务参数。
// 非 2xx 不折叠成 error：平台把并发上限等业务失败写在 4xx 正文里，调用方
// 需要原文判定，当作传输错误吞掉会改变既有调度行为。
package solver

import "context"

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
