package db

import "testing"

func TestRemoteKeyKeepsLegacyCTF2Format(t *testing.T) {
	// 存量行的 key 形如 ctf2:3:practice:ground-7:42，泛化后必须逐字节相同，
	// 否则已建的题会与账本失联。
	got := RemoteKey("ctf2", 3, "practice", "ground-7", "42")
	if got != "ctf2:3:practice:ground-7:42" {
		t.Fatalf("got %q", got)
	}
}

func TestRemoteKeyForOtherAdapters(t *testing.T) {
	cases := map[string]string{
		RemoteKey("ctfd", 1, "collection", "", "9"):               "ctfd:1:collection::9",
		RemoteKey("nssctf-arena", 2, "arena_attempt", "a-1", "7"): "nssctf-arena:2:arena_attempt:a-1:7",
	}
	for got, want := range cases {
		if got != want {
			t.Fatalf("got %q want %q", got, want)
		}
	}
}
