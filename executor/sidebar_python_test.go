package executor

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type sidebarFakeCommand struct {
	calls int
	args  []string
	bin   string
	stdin []byte
	run   func(ctx context.Context, bin string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

func (c *sidebarFakeCommand) Run(ctx context.Context, bin string, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	c.calls++
	c.bin = bin
	c.args = append([]string(nil), args...)
	if stdin != nil {
		c.stdin, _ = io.ReadAll(stdin)
	}
	if c.run != nil {
		return c.run(ctx, bin, args, stdin, stdout, stderr)
	}
	return 0, nil
}

func TestSidebarPythonDockerArgsIsolationFlags(t *testing.T) {
	args := SidebarPythonDockerArgs("ctf-sidebar-py-test", SidebarPythonImage)
	joined := " " + strings.Join(args, " ") + " "
	for _, want := range []string{
		" run ", " -i ", " --name ctf-sidebar-py-test ",
		" --pull=never ",
		" --label " + SidebarPythonContainerLabel + " ",
		" --network=none ", " --read-only ", " --cap-drop=ALL ",
		" --security-opt=no-new-privileges ", " --pids-limit=64 ",
		" --memory=256m ", " --memory-swap=256m ", " --cpus=1 ", " --user=65534:65534 ",
		" --tmpfs /work:rw,noexec,nosuid,size=64m ",
		" " + SidebarPythonImage + " ",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("docker args 缺少 %q: %v", want, args)
		}
	}
	tail := args[len(args)-3:]
	if tail[0] != "python3" || tail[1] != "-I" || tail[2] != "-" {
		t.Fatalf("argv 必须是 python3 -I -，got %v", tail)
	}
	for _, bad := range []string{"--privileged", "-v", "--volume", "--publish", "-p"} {
		if strings.Contains(joined, " "+bad+" ") {
			t.Fatalf("禁止参数 %q 出现: %v", bad, args)
		}
	}
	if strings.Contains(joined, " sh ") || strings.Contains(joined, " bash ") || strings.Contains(joined, " -c ") {
		t.Fatalf("不得经 Shell 执行: %v", args)
	}
}

func TestSidebarPythonOutputTruncationShared(t *testing.T) {
	cmd := &sidebarFakeCommand{run: func(_ context.Context, _ string, _ []string, _ io.Reader, stdout, stderr io.Writer) (int, error) {
		_, _ = stdout.Write([]byte(strings.Repeat("o", 200)))
		_, _ = stderr.Write([]byte(strings.Repeat("e", 200)))
		return 0, nil
	}}
	opts := SidebarPythonOptions{
		Limits:          SidebarPythonLimits{Timeout: time.Second, MaxOutputBytes: 128},
		command:         cmd,
		removeContainer: func(context.Context, string) error { return nil },
		newName:         func() string { return "ctf-sidebar-py-test" },
	}
	res, err := RunSidebarPython(context.Background(), "print(1)", opts)
	if err != nil {
		t.Fatalf("RunSidebarPython: %v", err)
	}
	if len(res.Stdout)+len(res.Stderr) != 128 || !res.Truncated {
		t.Fatalf("输出应共享 128 字节预算: stdout=%d stderr=%d truncated=%v", len(res.Stdout), len(res.Stderr), res.Truncated)
	}
	if string(cmd.stdin) != "print(1)" {
		t.Fatalf("代码应从 stdin 送入，got %q", cmd.stdin)
	}
	if cmd.args[len(cmd.args)-1] != "-" {
		t.Fatalf("argv 末尾必须是 -: %v", cmd.args)
	}
}

func TestSidebarPythonTimeoutReclaimsContainer(t *testing.T) {
	var removed []string
	var cleanupCtxErr error
	opts := SidebarPythonOptions{
		Limits: SidebarPythonLimits{Timeout: 30 * time.Millisecond},
		command: &sidebarFakeCommand{run: func(ctx context.Context, _ string, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			<-ctx.Done()
			return -1, ctx.Err()
		}},
		removeContainer: func(ctx context.Context, name string) error {
			removed = append(removed, name)
			cleanupCtxErr = ctx.Err()
			return nil
		},
		newName: func() string { return "ctf-sidebar-py-timeout" },
	}
	_, err := RunSidebarPython(context.Background(), "while True: pass", opts)
	if !errors.Is(err, ErrSidebarPythonTimeout) {
		t.Fatalf("err = %v, want timeout", err)
	}
	if len(removed) != 1 || removed[0] != "ctf-sidebar-py-timeout" {
		t.Fatalf("超时后必须强制回收容器: %v", removed)
	}
	if cleanupCtxErr != nil {
		t.Fatalf("清理必须使用未被取消的 ctx: %v", cleanupCtxErr)
	}
}

func TestSidebarPythonCancelReclaimsContainer(t *testing.T) {
	var removed []string
	opts := SidebarPythonOptions{
		Limits: SidebarPythonLimits{Timeout: 5 * time.Second},
		command: &sidebarFakeCommand{run: func(ctx context.Context, _ string, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
			<-ctx.Done()
			return -1, ctx.Err()
		}},
		removeContainer: func(_ context.Context, name string) error {
			removed = append(removed, name)
			return nil
		},
		newName: func() string { return "ctf-sidebar-py-cancel" },
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := RunSidebarPython(ctx, "print(1)", opts)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消后未返回")
	}
	if len(removed) != 1 || removed[0] != "ctf-sidebar-py-cancel" {
		t.Fatalf("取消后必须回收容器: %v", removed)
	}
}

func TestSidebarPythonDockerUnavailable(t *testing.T) {
	removed := 0
	base := SidebarPythonOptions{
		removeContainer: func(context.Context, string) error { removed++; return nil },
		newName:         func() string { return "ctf-sidebar-py-test" },
	}
	opts := base
	opts.command = &sidebarFakeCommand{run: func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) (int, error) {
		return -1, exec.ErrNotFound
	}}
	if _, err := RunSidebarPython(context.Background(), "print(1)", opts); !errors.Is(err, ErrSidebarPythonUnavailable) {
		t.Fatalf("二进制缺失应报告 blocked，got %v", err)
	}

	opts2 := base
	opts2.command = &sidebarFakeCommand{run: func(_ context.Context, _ string, _ []string, _ io.Reader, _, stderr io.Writer) (int, error) {
		_, _ = stderr.Write([]byte("Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?"))
		return 1, nil
	}}
	if _, err := RunSidebarPython(context.Background(), "print(1)", opts2); !errors.Is(err, ErrSidebarPythonUnavailable) {
		t.Fatalf("daemon 不可用应报告 blocked，got %v", err)
	}
	if removed != 2 {
		t.Fatalf("每次调用都应尝试清理: %d", removed)
	}
}

func TestSidebarPythonExitCodeSurfaced(t *testing.T) {
	opts := SidebarPythonOptions{
		command: &sidebarFakeCommand{run: func(_ context.Context, _ string, _ []string, _ io.Reader, _, stderr io.Writer) (int, error) {
			_, _ = stderr.Write([]byte("boom"))
			return 2, nil
		}},
		removeContainer: func(context.Context, string) error { return nil },
		newName:         func() string { return "ctf-sidebar-py-test" },
	}
	res, err := RunSidebarPython(context.Background(), "raise SystemExit(2)", opts)
	if err != nil {
		t.Fatalf("用户代码退出码不应作为基础设施错误: %v", err)
	}
	if res.ExitCode != 2 || !strings.Contains(res.Stderr, "boom") {
		t.Fatalf("res = %+v", res)
	}
}

func TestSidebarPythonCodeLimits(t *testing.T) {
	opts := SidebarPythonOptions{removeContainer: func(context.Context, string) error { return nil }}
	if _, err := RunSidebarPython(context.Background(), "   ", opts); !errors.Is(err, ErrSidebarPythonCodeEmpty) {
		t.Fatalf("空代码 err = %v", err)
	}
	if _, err := RunSidebarPython(context.Background(), strings.Repeat("x", sidebarPythonMaxCodeBytes+1), opts); !errors.Is(err, ErrSidebarPythonCodeTooBig) {
		t.Fatalf("超大代码 err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RunSidebarPython(ctx, "print(1)", opts); !errors.Is(err, context.Canceled) {
		t.Fatalf("已取消 ctx err = %v", err)
	}
}

func TestSidebarPythonCleanupFailureIsFatal(t *testing.T) {
	t.Run("执行成功后清理失败", func(t *testing.T) {
		opts := SidebarPythonOptions{
			command:         &sidebarFakeCommand{},
			removeContainer: func(context.Context, string) error { return errors.New("rm failed") },
			newName:         func() string { return "ctf-sidebar-py-test" },
		}
		res, err := RunSidebarPython(context.Background(), "print(1)", opts)
		if !errors.Is(err, ErrSidebarPythonCleanupFailed) {
			t.Fatalf("清理失败必须是可识别的致命错误，got %v", err)
		}
		if res.ExitCode != 0 {
			t.Fatalf("res = %+v", res)
		}
		if strings.Contains(err.Error(), "已强制回收") {
			t.Fatalf("不得谎报容器已回收: %v", err)
		}
	})

	t.Run("超时后清理失败", func(t *testing.T) {
		opts := SidebarPythonOptions{
			Limits: SidebarPythonLimits{Timeout: 20 * time.Millisecond},
			command: &sidebarFakeCommand{run: func(ctx context.Context, _ string, _ []string, _ io.Reader, _, _ io.Writer) (int, error) {
				<-ctx.Done()
				return -1, ctx.Err()
			}},
			removeContainer: func(context.Context, string) error { return errors.New("rm failed") },
			newName:         func() string { return "ctf-sidebar-py-timeout" },
		}
		res, err := RunSidebarPython(context.Background(), "while True: pass", opts)
		if !errors.Is(err, ErrSidebarPythonCleanupFailed) {
			t.Fatalf("超时+清理失败必须报告致命错误，got %v", err)
		}
		if !res.TimedOut {
			t.Fatalf("结果仍应标记超时: %+v", res)
		}
		if errors.Is(err, ErrSidebarPythonTimeout) {
			t.Fatalf("清理失败不能被降级为普通超时: %v", err)
		}
	})
}

func TestSidebarPythonMissingImageIsBlocked(t *testing.T) {
	cmd := &sidebarFakeCommand{run: func(_ context.Context, _ string, _ []string, _ io.Reader, _, stderr io.Writer) (int, error) {
		_, _ = stderr.Write([]byte("Unable to find image '" + SidebarPythonImage + "' locally\ndocker: Error response from daemon: No such image: " + SidebarPythonImage))
		return 125, nil
	}}
	opts := SidebarPythonOptions{
		command:         cmd,
		removeContainer: func(context.Context, string) error { return nil },
		newName:         func() string { return "ctf-sidebar-py-missing" },
	}
	_, err := RunSidebarPython(context.Background(), "print(1)", opts)
	if !errors.Is(err, ErrSidebarPythonImageMissing) {
		t.Fatalf("镜像缺失应报告 blocked，got %v", err)
	}
	if cmd.calls != 1 {
		t.Fatalf("不得重试或隐式拉取镜像: calls=%d", cmd.calls)
	}
	joined := " " + strings.Join(cmd.args, " ") + " "
	if !strings.Contains(joined, " --pull=never ") {
		t.Fatalf("docker run 必须带 --pull=never: %v", cmd.args)
	}
	if strings.Contains(joined, " pull ") {
		t.Fatalf("不得隐式 pull: %v", cmd.args)
	}
}

func TestSidebarPythonListOrphanArgsFilterByLabel(t *testing.T) {
	joined := " " + strings.Join(sidebarDockerListOrphanArgs(), " ") + " "
	if !strings.Contains(joined, " ps -aq --filter label="+SidebarPythonContainerLabel+" ") {
		t.Fatalf("孤儿列表必须按归属标签过滤: %v", sidebarDockerListOrphanArgs())
	}
}

func TestCleanupOrphanSidebarPythonContainers(t *testing.T) {
	list := func(context.Context) ([]string, error) { return []string{"ctf-sidebar-py-a", "ctf-sidebar-py-b"}, nil }
	var removed []string
	remove := func(_ context.Context, name string) error {
		removed = append(removed, name)
		return nil
	}
	n, err := cleanupOrphanSidebarPythonContainers(context.Background(), list, remove)
	if err != nil || n != 2 {
		t.Fatalf("清理结果 n=%d err=%v", n, err)
	}
	if strings.Join(removed, ",") != "ctf-sidebar-py-a,ctf-sidebar-py-b" {
		t.Fatalf("只应删除标签筛选出的容器: %v", removed)
	}

	failB := func(_ context.Context, name string) error {
		if name == "ctf-sidebar-py-b" {
			return errors.New("rm failed")
		}
		return nil
	}
	n, err = cleanupOrphanSidebarPythonContainers(context.Background(), list, failB)
	if err == nil || n != 1 {
		t.Fatalf("部分失败应保留计数并报告错误: n=%d err=%v", n, err)
	}

	listErr := func(context.Context) ([]string, error) { return nil, errors.New("docker down") }
	if _, err := cleanupOrphanSidebarPythonContainers(context.Background(), listErr, remove); err == nil {
		t.Fatal("列出失败必须报告错误")
	}
}

// TestSidebarPythonDockerRealSandbox 是实机验证：本机 Docker 与镜像存在时才运行。
func TestSidebarPythonDockerRealSandbox(t *testing.T) {
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker 不可用，跳过实机验证")
	}
	if err := exec.Command("docker", "image", "inspect", SidebarPythonImage).Run(); err != nil {
		t.Skipf("本机没有镜像 %s，跳过实机验证", SidebarPythonImage)
	}

	t.Run("positive data processing", func(t *testing.T) {
		res, err := RunSidebarPython(context.Background(), "print(sum(range(6)))", SidebarPythonOptions{})
		if err != nil {
			t.Fatalf("RunSidebarPython: %v (stderr=%s)", err, res.Stderr)
		}
		if res.ExitCode != 0 || strings.TrimSpace(res.Stdout) != "15" {
			t.Fatalf("res = %+v", res)
		}
	})

	t.Run("no network", func(t *testing.T) {
		code := "import socket\n" +
			"try:\n" +
			"    socket.create_connection(('1.1.1.1', 80), timeout=2)\n" +
			"    print('NETWORK_OK')\n" +
			"except OSError:\n" +
			"    print('NETWORK_BLOCKED')\n"
		res, err := RunSidebarPython(context.Background(), code, SidebarPythonOptions{})
		if err != nil {
			t.Fatalf("RunSidebarPython: %v (stderr=%s)", err, res.Stderr)
		}
		if !strings.Contains(res.Stdout, "NETWORK_BLOCKED") {
			t.Fatalf("容器不应有网络: %+v", res)
		}
	})

	t.Run("host path isolated", func(t *testing.T) {
		code := "import os\nprint(os.path.exists('/d/_Project/CTFTutor/AGENTS.md'))\n"
		res, err := RunSidebarPython(context.Background(), code, SidebarPythonOptions{})
		if err != nil {
			t.Fatalf("RunSidebarPython: %v (stderr=%s)", err, res.Stderr)
		}
		if strings.TrimSpace(res.Stdout) != "False" {
			t.Fatalf("宿主机路径不应可见: %+v", res)
		}
	})

	t.Run("timeout reclaims container", func(t *testing.T) {
		res, err := RunSidebarPython(context.Background(),
			"import time\nwhile True:\n    time.sleep(0.5)\n",
			SidebarPythonOptions{Limits: SidebarPythonLimits{Timeout: 2 * time.Second}})
		if !errors.Is(err, ErrSidebarPythonTimeout) {
			t.Fatalf("err = %v, want timeout", err)
		}
		if !res.TimedOut {
			t.Fatalf("TimedOut 未置位: %+v", res)
		}
	})

	t.Run("non root user", func(t *testing.T) {
		res, err := RunSidebarPython(context.Background(), "import os\nprint(os.getuid())\n", SidebarPythonOptions{})
		if err != nil {
			t.Fatalf("RunSidebarPython: %v (stderr=%s)", err, res.Stderr)
		}
		if strings.TrimSpace(res.Stdout) != "65534" {
			t.Fatalf("容器应以 65534 运行: %+v", res)
		}
	})
}
