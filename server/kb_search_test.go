package server

import (
	"encoding/json"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

func kbSearchTestTeaching(t *testing.T) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(db.KBTeaching{
		Definition:  "会话令牌可预测导致身份伪造",
		Recognition: []string{"登录后 302 跳转且 Cookie 值呈递增规律"},
		Procedure:   []string{"重复登录比对 Set-Cookie 值"},
		Tools:       []string{"Burp Suite"},
		Pitfalls:    []string{"Cookie 解码后长度变化易误判"},
	})
	if err != nil {
		t.Fatalf("marshal teaching: %v", err)
	}
	return raw
}

func kbSearchTestNode(t *testing.T) db.KBNode {
	t.Helper()
	return db.KBNode{
		ID:       "kb-session-forge",
		Name:     "会话令牌伪造",
		Aliases:  []string{"session forgery"},
		Teaching: kbSearchTestTeaching(t),
	}
}

func TestKBSearchReason(t *testing.T) {
	base := kbSearchTestNode(t)
	priority := base
	priority.Name = "Cookie 解码陷阱"

	cases := []struct {
		name string
		node db.KBNode
		q    string
		want string
	}{
		{name: "id 命中", node: base, q: "kb-session", want: "id"},
		{name: "名称命中", node: base, q: "令牌伪造", want: "名称"},
		{name: "别名命中", node: base, q: "session for", want: "别名"},
		{name: "定义命中", node: base, q: "身份伪造", want: "定义"},
		{name: "识别信号命中", node: base, q: "302", want: "识别信号"},
		{name: "操作步骤命中", node: base, q: "set-cookie", want: "操作步骤"},
		{name: "常见坑命中", node: base, q: "解码", want: "常见坑"},
		{name: "工具命中", node: base, q: "burp", want: "工具"},
		{name: "大写查询命中小写正文", node: base, q: "BURP SUITE", want: "工具"},
		{name: "名称优先于常见坑", node: priority, q: "解码", want: "名称"},
		{name: "无命中", node: base, q: "ssrf", want: ""},
		{name: "空白查询", node: base, q: "   ", want: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := kbSearchReason(tc.node, tc.q); got != tc.want {
				t.Fatalf("kbSearchReason(q=%q) = %q, want %q", tc.q, got, tc.want)
			}
		})
	}
}
