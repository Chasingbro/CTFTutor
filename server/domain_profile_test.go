package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestInferChallengeProfile(t *testing.T) {
	cases := []struct {
		name        string
		title       string
		desc        string
		attachments []string
		want        string
	}{
		{name: "pwn ret2libc", title: "pwn-baby", desc: "stack overflow with ret2libc and rop gadgets", want: ProfileBinary},
		{name: "tcache uaf", title: "heap challenge", desc: "uaf tcache poison, sigsegv under gdb", want: ProfileBinary},
		{name: "fuzz afl", title: "Fuzz Me", desc: "AFL++ fuzzing target, checksec and ASAN", want: ProfileBinary},
		{name: "reverse", title: "Reverse 101", desc: "binary reverse engineering with ghidra", want: ProfileBinary},
		{name: "attachment elf", title: "mystery", desc: "remote tcp service", attachments: []string{"chall.elf"}, want: ProfileBinary},
		{name: "attachment cpp", title: "mystery", desc: "source provided", attachments: []string{"/tmp/src/foo.cpp"}, want: ProfileBinary},
		{name: "zh stack", title: "栈溢出入门", desc: "二进制 栈溢出 利用", want: ProfileBinary},
		{name: "zh heap", title: "堆利用实战", desc: "堆利用 tcache", want: ProfileBinary},
		{name: "web sqli", title: "Web Login", desc: "SQL injection in PHP portal", want: ProfilePentest},
		{name: "web upload", title: "Upload Lab", desc: "文件上传漏洞 与 反序列化", want: ProfilePentest},
		{name: "intranet", title: "内网渗透", desc: "横向移动 获取 OA 面板权限", want: ProfilePentest},
		{name: "property not rop", title: "Property Management", desc: "web portal admin panel", want: ProfilePentest},
		{name: "plain misc", title: "Misc", desc: "no hints here", want: ProfilePentest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := InferChallengeProfile(tc.title, tc.desc, tc.attachments); got != tc.want {
				t.Fatalf("InferChallengeProfile(%q, %q, %v) = %q, want %q", tc.title, tc.desc, tc.attachments, got, tc.want)
			}
		})
	}
}

func TestNormalizeDomainProfileAndModelKey(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{"binary", ProfileBinary},
		{" BINARY ", ProfileBinary},
		{"pentest", ProfilePentest},
		{"cloud", ProfilePentest},
		{"", ProfilePentest},
	}
	for _, tc := range cases {
		if got := NormalizeDomainProfile(tc.raw); got != tc.want {
			t.Fatalf("NormalizeDomainProfile(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
	s := &Server{}
	if got := s.ResolveProfileModelKey(ProfileBinary); got != "worker-binary" {
		t.Fatalf("binary model key = %q, want worker-binary", got)
	}
	if got := s.ResolveProfileModelKey(ProfilePentest); got != "worker" {
		t.Fatalf("pentest model key = %q, want worker", got)
	}
	if got := s.ResolveProfileModelKey("invalid"); got != "worker" {
		t.Fatalf("invalid model key = %q, want worker", got)
	}
}

func TestProfileContainerLeaseAndIdleReap(t *testing.T) {
	const taskID = int64(9800101)
	clearProfileContainerLeases(taskID)
	t.Cleanup(func() { clearProfileContainerLeases(taskID) })

	origRun := benchmarkDockerRun
	var mu sync.Mutex
	var rmCalls []string
	benchmarkDockerRun = func(_ context.Context, args ...string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(args) >= 3 && args[0] == "rm" && args[1] == "-f" {
			rmCalls = append(rmCalls, args[2])
		}
		return "", nil
	}
	t.Cleanup(func() { benchmarkDockerRun = origRun })

	const workers = 64
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			AcquireProfileContainer(taskID, ProfileBinary)
		}()
	}
	close(start)
	wg.Wait()

	key := profileContainerKey{taskID: taskID, profile: ProfileBinary}
	profileContainerLeasesMu.Lock()
	lease := profileContainerLeases[key]
	if lease == nil || lease.activeRefs != workers {
		refs := 0
		if lease != nil {
			refs = lease.activeRefs
		}
		profileContainerLeasesMu.Unlock()
		t.Fatalf("activeRefs = %d, want %d", refs, workers)
	}
	// 即使空闲时间已超 TTL，只要还有活跃引用就绝不回收。
	lease.lastUsedAt = time.Now().Add(-time.Hour)
	profileContainerLeasesMu.Unlock()

	if got := ReapIdleProfileContainers(context.Background(), 10*time.Minute); len(got) != 0 {
		t.Fatalf("reaped with active refs: %v", got)
	}
	mu.Lock()
	if len(rmCalls) != 0 {
		mu.Unlock()
		t.Fatalf("unexpected rm calls while leased: %v", rmCalls)
	}
	mu.Unlock()

	for i := 0; i < workers; i++ {
		ReleaseProfileContainer(taskID, ProfileBinary)
	}
	profileContainerLeasesMu.Lock()
	if lease.activeRefs != 0 {
		refs := lease.activeRefs
		profileContainerLeasesMu.Unlock()
		t.Fatalf("activeRefs after release = %d, want 0", refs)
	}
	lease.lastUsedAt = time.Now().Add(-time.Hour)
	profileContainerLeasesMu.Unlock()

	// 主容器（pentest）永不被空闲回收。
	AcquireProfileContainer(taskID, ProfilePentest)
	ReleaseProfileContainer(taskID, ProfilePentest)
	pkey := profileContainerKey{taskID: taskID, profile: ProfilePentest}
	profileContainerLeasesMu.Lock()
	profileContainerLeases[pkey].lastUsedAt = time.Now().Add(-time.Hour)
	profileContainerLeasesMu.Unlock()

	reaped := ReapIdleProfileContainers(context.Background(), 10*time.Minute)
	wantName := benchmarkWorkerContainerNameForProfile(taskID, ProfileBinary)
	if len(reaped) != 1 || reaped[0] != wantName {
		t.Fatalf("reaped = %v, want [%s]", reaped, wantName)
	}
	mu.Lock()
	if len(rmCalls) != 1 || rmCalls[0] != wantName {
		mu.Unlock()
		t.Fatalf("rm calls = %v, want [%s]", rmCalls, wantName)
	}
	mu.Unlock()

	profileContainerLeasesMu.Lock()
	_, binaryExists := profileContainerLeases[key]
	_, pentestExists := profileContainerLeases[pkey]
	profileContainerLeasesMu.Unlock()
	if binaryExists {
		t.Fatalf("binary lease should be removed after reap")
	}
	if !pentestExists {
		t.Fatalf("pentest lease must never be reaped")
	}
}

func TestCleanupBenchmarkWorkerContainerRemovesAllProfiles(t *testing.T) {
	const taskID = int64(9800202)
	clearProfileContainerLeases(taskID)
	t.Cleanup(func() { clearProfileContainerLeases(taskID) })

	origRun := benchmarkDockerRun
	var mu sync.Mutex
	var rmNames []string
	benchmarkDockerRun = func(_ context.Context, args ...string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if len(args) >= 3 && args[0] == "rm" && args[1] == "-f" {
			rmNames = append(rmNames, args[2])
		}
		return "", nil
	}
	t.Cleanup(func() { benchmarkDockerRun = origRun })

	AcquireProfileContainer(taskID, ProfilePentest)
	AcquireProfileContainer(taskID, ProfileBinary)

	cleanupBenchmarkWorkerContainer(taskID)

	wantPrimary := benchmarkWorkerContainerName(taskID)
	wantBinary := benchmarkWorkerContainerNameForProfile(taskID, ProfileBinary)
	if wantBinary != wantPrimary+"-binary" {
		t.Fatalf("unexpected binary container name %q (primary %q)", wantBinary, wantPrimary)
	}
	mu.Lock()
	got := append([]string(nil), rmNames...)
	mu.Unlock()
	seen := map[string]bool{}
	for _, n := range got {
		seen[n] = true
	}
	if !seen[wantPrimary] || !seen[wantBinary] {
		t.Fatalf("cleanup rm calls = %v, want both %s and %s", got, wantPrimary, wantBinary)
	}

	profileContainerLeasesMu.Lock()
	remaining := 0
	for k := range profileContainerLeases {
		if k.taskID == taskID {
			remaining++
		}
	}
	profileContainerLeasesMu.Unlock()
	if remaining != 0 {
		t.Fatalf("lease records for task %d not cleared: %d left", taskID, remaining)
	}
}

func TestActivateProfileToolValidation(t *testing.T) {
	s := &Server{}
	tool := s.activateProfileTool(1, "chal:a-1", 0)
	if tool.Name() != "activate_profile" {
		t.Fatalf("tool name = %q, want activate_profile", tool.Name())
	}
	res, err := tool.Call(context.Background(), json.RawMessage(`{"profile":"cloud","reason":"bad"}`), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Flatten(), "pentest 或 binary") {
		t.Fatalf("invalid profile not rejected: %+v", res)
	}
	// 无数据库绑定时应返回明确错误而不是 panic。
	res, err = tool.Call(context.Background(), json.RawMessage(`{"profile":"pentest"}`), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected DB unavailable error without server manager: %+v", res)
	}
}
