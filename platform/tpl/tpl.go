// Package tpl 是模板渲染与 JSON 提取的共享内核：{{var}} 替换、JSONPath 取值、
// extract 表达式求值。agenthub 的 http-template 规则与 platform/spec 的适配器
// Op 都建立在它之上。
package tpl

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// VarRe 匹配 {{ name }}；name 只允许小写字母与下划线。
var VarRe = regexp.MustCompile(`\{\{\s*([a-z_]+)\s*\}\}`)

// Render 替换 vars 中存在的变量；未知变量原样保留（调用前应先 CheckVars）。
func Render(s string, vars map[string]string) string {
	return VarRe.ReplaceAllStringFunc(s, func(m string) string {
		name := VarRe.FindStringSubmatch(m)[1]
		if v, ok := vars[name]; ok {
			return v
		}
		return m
	})
}

// CheckVars 遍历模板串里的变量，逐个交给 check 判定；check 返回的错误原样上抛，
// 以便调用方保留自己的错误文案（agenthub 的 {{id}} 特例即靠此实现）。
func CheckVars(s string, check func(name string) error) error {
	for _, m := range VarRe.FindAllStringSubmatch(s, -1) {
		if err := check(m[1]); err != nil {
			return err
		}
	}
	return nil
}

// SplitLiteral 拆分 "$.a.b == 'v'"：含 == 时返回 (path, value, true)。
func SplitLiteral(expr string) (path, value string, ok bool) {
	i := strings.Index(expr, "==")
	if i < 0 {
		return "", "", false
	}
	path = strings.TrimSpace(expr[:i])
	value = strings.Trim(strings.TrimSpace(expr[i+2:]), `"'`)
	return path, value, true
}

// Extract 求值一条 extract 表达式：比较式返回 bool，纯 JSONPath 返回原值；
// 路径取不到即报错——提取不出就是不通，不做静默零值。
func Extract(obj any, expr string) (any, error) {
	expr = strings.TrimSpace(expr)
	if path, want, ok := SplitLiteral(expr); ok {
		got, found := JSONPathGet(obj, path)
		if !found {
			return nil, fmt.Errorf("提取路径不存在: %s", path)
		}
		return fmt.Sprint(got) == want, nil
	}
	v, found := JSONPathGet(obj, expr)
	if !found {
		return nil, fmt.Errorf("提取路径不存在: %s", expr)
	}
	return v, nil
}

// JSONPathGet 极简 JSONPath：$.a.b[0].c；不支持通配、过滤与递归。
func JSONPathGet(obj any, path string) (any, bool) {
	p := strings.TrimSpace(path)
	if !strings.HasPrefix(p, "$") {
		return nil, false
	}
	p = strings.TrimPrefix(p, "$")
	cur := obj
	for _, seg := range splitJSONPath(p) {
		switch {
		case seg.index >= 0:
			arr, ok := cur.([]any)
			if !ok || seg.index >= len(arr) {
				return nil, false
			}
			cur = arr[seg.index]
		default:
			m, ok := cur.(map[string]any)
			if !ok {
				return nil, false
			}
			v, ok := m[seg.name]
			if !ok {
				return nil, false
			}
			cur = v
		}
	}
	return cur, true
}

type jsonPathSeg struct {
	name  string
	index int
}

func splitJSONPath(p string) []jsonPathSeg {
	out := []jsonPathSeg{}
	for _, part := range strings.Split(p, ".") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if i := strings.IndexByte(part, '['); i >= 0 && strings.HasSuffix(part, "]") {
			name := part[:i]
			idx, err := strconv.Atoi(part[i+1 : len(part)-1])
			if err != nil {
				continue
			}
			if name != "" {
				out = append(out, jsonPathSeg{name: name, index: -1})
			}
			out = append(out, jsonPathSeg{index: idx})
			continue
		}
		out = append(out, jsonPathSeg{name: part, index: -1})
	}
	return out
}
