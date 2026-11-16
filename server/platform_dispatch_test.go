package server

import (
	"errors"
	"testing"

	"github.com/Autumn-27/artex/db"
	"github.com/Autumn-27/artex/platform"
	"github.com/Autumn-27/artex/platform/ctf2"
)

func TestAdapterKeyForAccount(t *testing.T) {
	s := &Server{}
	cases := []struct {
		acct db.PlatformAccount
		want string
	}{
		{db.PlatformAccount{Platform: "ctf2"}, "ctf2"},
		{db.PlatformAccount{Platform: ""}, "ctf2"}, // 存量行 platform 列可能为空，按 ctf2 兜底
		{db.PlatformAccount{Platform: "ctfd"}, "ctfd"},
	}
	for _, c := range cases {
		if got := s.adapterKeyFor(c.acct); got != c.want {
			t.Errorf("adapterKeyFor(%q) = %q, want %q", c.acct.Platform, got, c.want)
		}
	}
}

func TestClientForAdapterKeyRejectsUnknown(t *testing.T) {
	// P0 只认 ctf2；未知 adapter 必须返回可判定错误，不能 panic。
	s := &Server{}
	if _, err := s.clientForAdapterKey("ctfd", nil); err == nil || !errors.Is(err, platform.ErrCapabilityUnsupported) {
		t.Fatalf("got %v", err)
	}
}

func TestClientForAdapterKeyWrapsCTF2(t *testing.T) {
	s := &Server{}
	cli, err := s.clientForAdapterKey("ctf2", ctf2.New("https://ctf2.example", "tok", nil))
	if err != nil || cli.AdapterKey() != "ctf2" {
		t.Fatalf("cli=%v err=%v", cli, err)
	}
	if _, err := s.clientForAdapterKey("", nil); err == nil {
		t.Fatal("空 key + nil 客户端必须报错（空 key 走 ctf2 分支，但客户端缺失）")
	}
}
