package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"
	"github.com/Chasingbro/ctftutor/db"
)

// criticTestHooks 是一个记录调用的内层钩子；critic 必须把每个回调先转给它。
type criticTestHooks struct {
	pre      []string
	post     []string
	stops    int
	prevent  bool
	blocking []string
}

func (h *criticTestHooks) PreToolUse(_ context.Context, name string, _ []byte) (bool, string, []byte) {
	h.pre = append(h.pre, name)
	return false, "", nil
}

func (h *criticTestHooks) PostToolUse(_ context.Context, name string, _, _ []byte, _ bool) {
	h.post = append(h.post, name)
}

func (h *criticTestHooks) Stop(_ context.Context, _ []llm.Message) (bool, []string, string) {
	h.stops++
	return h.prevent, h.blocking, ""
}

// criticTestAdvisor 是纯桩顾问：记录收到的 dossier，返回带标记的固定文本。
type criticTestAdvisor struct {
	dossiers []string
	text     string
	err      error
}

func (a *criticTestAdvisor) advise(_ context.Context, dossier string) (string, error) {
	a.dossiers = append(a.dossiers, dossier)
	if a.err != nil {
		return "", a.err
	}
	return a.text, nil
}

func newTestCritic(t *testing.T, inner *criticTestHooks, adv *criticTestAdvisor) (*criticHooks, *[]db.Activity) {
	t.Helper()
	emitted := &[]db.Activity{}
	c := newCriticHooks(inner, nil, func(a db.Activity) { *emitted = append(*emitted, a) }, 7, 11, nil)
	if adv != nil {
		c.advisor = adv.advise
	} else {
		c.advisor = nil
	}
	return c, emitted
}

func failBash(t *testing.T, c *criticHooks, cmd string) {
	t.Helper()
	c.PostToolUse(t.Context(), "Bash", []byte(cmd), []byte("bash: boom: command failed"), true)
}

func TestCriticIgnoresReadFailures(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "advice"}
	c, emitted := newTestCritic(t, inner, adv)

	for i := 0; i < 5; i++ {
		c.PostToolUse(t.Context(), "Read", []byte("notes.txt"), []byte("no such file"), true)
	}
	if len(adv.dossiers) != 0 {
		t.Fatalf("读类工具失败不应触发 critic，实际触发 %d 次", len(adv.dossiers))
	}
	if len(*emitted) != 0 {
		t.Fatalf("读类工具失败不应产生 critic 活动记录，实际 %d 条", len(*emitted))
	}
	if block, _, _ := c.PreToolUse(t.Context(), "Bash", []byte("id")); block {
		t.Fatal("未触发时不应拦截 Bash")
	}
}

func TestCriticTriggersOnThirdFailure(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "先证伪「目录存在」"}
	c, emitted := newTestCritic(t, inner, adv)

	failBash(t, c, "curl http://127.0.0.1:8080/admin")
	failBash(t, c, "curl http://127.0.0.1:8080/login")
	if len(adv.dossiers) != 0 {
		t.Fatalf("两次失败不应触发，实际触发 %d 次", len(adv.dossiers))
	}
	failBash(t, c, "curl http://127.0.0.1:8080/api")

	if len(adv.dossiers) != 1 {
		t.Fatalf("第三次连续失败应触发一次，实际 %d 次", len(adv.dossiers))
	}
	if !strings.Contains(adv.dossiers[0], "127.0.0.1:8080/admin") ||
		!strings.Contains(adv.dossiers[0], "127.0.0.1:8080/login") {
		t.Fatalf("dossier 应包含之前的命令，实际：%s", adv.dossiers[0])
	}
	if len(*emitted) != 1 {
		t.Fatalf("期望 1 条 critic 活动记录，实际 %d 条", len(*emitted))
	}
	if got := (*emitted)[0]; got.Worker != "critic" || got.Kind != "critic" || !strings.Contains(got.Summary, "第 1 次") {
		t.Fatalf("活动记录字段不符：%+v", got)
	}
	if got := (*emitted)[0].Detail; got != "先证伪「目录存在」" {
		t.Fatalf("活动记录 detail 应是顾问文本，实际 %q", got)
	}
	// 内层钩子必须仍然收到每个回调。
	if len(inner.post) != 3 {
		t.Fatalf("内层 PostToolUse 应收到 3 次，实际 %d 次", len(inner.post))
	}
}

func TestCriticBlocksNextBlindRetryOnce(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "换一条最小证伪实验"}
	c, _ := newTestCritic(t, inner, adv)

	failBash(t, c, "a")
	failBash(t, c, "b")
	failBash(t, c, "c")

	block, msg, _ := c.PreToolUse(t.Context(), "Bash", []byte("d"))
	if !block {
		t.Fatal("触发后紧接的 Bash 应被拦截一次")
	}
	if !strings.Contains(msg, "【Critic 反向证伪提醒】") || !strings.Contains(msg, "换一条最小证伪实验") {
		t.Fatalf("拦截消息应包含提醒正文，实际：%s", msg)
	}
	if block, _, _ := c.PreToolUse(t.Context(), "Bash", []byte("e")); block {
		t.Fatal("提醒只能消耗一次，第二次调用应放行")
	}
	if len(inner.pre) != 2 {
		t.Fatalf("内层 PreToolUse 应收到 2 次，实际 %d 次", len(inner.pre))
	}
}

func TestCriticAllowsPivotTools(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "提醒正文"}
	c, _ := newTestCritic(t, inner, adv)

	failBash(t, c, "a")
	failBash(t, c, "b")
	failBash(t, c, "c")

	for _, name := range []string{"record_fact", "run_probe"} {
		if block, msg, _ := c.PreToolUse(t.Context(), name, nil); block {
			t.Fatalf("换向工具 %s 不应被拦截，实际被拦：%s", name, msg)
		}
	}
	block, msg, _ := c.PreToolUse(t.Context(), "Bash", []byte("d"))
	if !block {
		t.Fatal("换向工具之后提醒仍应存在，Bash 应被拦截")
	}
	if !strings.Contains(msg, "提醒正文") {
		t.Fatalf("提醒内容被换向工具消耗了：%s", msg)
	}
}

func TestCriticResetsOnProgress(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "advice"}
	c, _ := newTestCritic(t, inner, adv)

	failBash(t, c, "a")
	failBash(t, c, "b")
	c.PostToolUse(t.Context(), "record_fact", []byte(`{"summary":"x"}`), []byte("ok"), false)
	failBash(t, c, "c")
	failBash(t, c, "d")

	if len(adv.dossiers) != 0 {
		t.Fatalf("record_fact 成功应清零连败，实际仍触发 %d 次", len(adv.dossiers))
	}
}

func TestCriticSuccessfulToolResetsStreak(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "advice"}
	c, _ := newTestCritic(t, inner, adv)

	failBash(t, c, "before-success-1")
	failBash(t, c, "before-success-2")
	if len(adv.dossiers) != 0 {
		t.Fatalf("两次失败不应触发，实际触发 %d 次", len(adv.dossiers))
	}

	// 执行类工具成功一次即打断连败；阈值语义是「连续」失败而非累计失败。
	c.PostToolUse(t.Context(), "Bash", []byte("ls -la"), []byte("ok"), false)

	failBash(t, c, "after-success-1")
	failBash(t, c, "after-success-2")
	if len(adv.dossiers) != 0 {
		t.Fatalf("成功执行应清零连败，累计失败不应触发，实际触发 %d 次", len(adv.dossiers))
	}

	failBash(t, c, "after-success-3")
	if len(adv.dossiers) != 1 {
		t.Fatalf("成功之后重新凑满三次连续失败应触发一次，实际 %d 次", len(adv.dossiers))
	}
	if strings.Contains(adv.dossiers[0], "before-success") {
		t.Fatalf("新连败的 dossier 不应包含成功之前的失败样本，实际：%s", adv.dossiers[0])
	}
	for _, want := range []string{"after-success-1", "after-success-2", "after-success-3"} {
		if !strings.Contains(adv.dossiers[0], want) {
			t.Fatalf("dossier 应只包含新连败的 %q，实际：%s", want, adv.dossiers[0])
		}
	}
}

func TestCriticCapsAtTwo(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "advice"}
	c, emitted := newTestCritic(t, inner, adv)

	for i := 0; i < 6; i++ {
		failBash(t, c, "same")
	}
	if len(adv.dossiers) != 2 {
		t.Fatalf("单次 run 最多触发 2 次，实际 %d 次", len(adv.dossiers))
	}
	if len(*emitted) != 2 {
		t.Fatalf("期望 2 条 critic 活动记录，实际 %d 条", len(*emitted))
	}
	if !strings.Contains((*emitted)[1].Summary, "第 2 次") {
		t.Fatalf("第二条记录应标注第 2 次，实际：%s", (*emitted)[1].Summary)
	}
}

func TestCriticStopInjectsPending(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "收工前先做一次证伪"}
	c, _ := newTestCritic(t, inner, adv)

	failBash(t, c, "a")
	failBash(t, c, "b")
	failBash(t, c, "c")

	prevent, blocking, _ := c.Stop(t.Context(), nil)
	if prevent {
		t.Fatal("Stop 不应硬终止")
	}
	if len(blocking) != 1 || !strings.Contains(blocking[0], "收工前先做一次证伪") {
		t.Fatalf("Stop 应注入一条待送达提醒，实际：%v", blocking)
	}
	if _, blocking, _ := c.Stop(t.Context(), nil); len(blocking) != 0 {
		t.Fatalf("提醒只能注入一次，实际：%v", blocking)
	}
	if inner.stops != 2 {
		t.Fatalf("内层 Stop 应收到 2 次，实际 %d 次", inner.stops)
	}
}

func TestCriticStopKeepsInnerPrevent(t *testing.T) {
	inner := &criticTestHooks{prevent: true}
	adv := &criticTestAdvisor{text: "advice"}
	c, _ := newTestCritic(t, inner, adv)

	failBash(t, c, "a")
	failBash(t, c, "b")
	failBash(t, c, "c")

	prevent, _, _ := c.Stop(t.Context(), nil)
	if !prevent {
		t.Fatal("内层硬终止时 critic 必须继续返回 prevent")
	}
}

func TestCriticFallsBackWithoutProvider(t *testing.T) {
	inner := &criticTestHooks{}
	c, emitted := newTestCritic(t, inner, nil) // advisor=nil == 无模型

	failBash(t, c, "a")
	failBash(t, c, "b")
	failBash(t, c, "c")

	if len(*emitted) != 1 {
		t.Fatalf("期望 1 条记录，实际 %d 条", len(*emitted))
	}
	if detail := (*emitted)[0].Detail; !strings.Contains(detail, "反向证伪") {
		t.Fatalf("无模型时应使用确定性中文提醒，实际：%q", detail)
	}
}

func TestCriticDetectsSignalInResult(t *testing.T) {
	inner := &criticTestHooks{}
	adv := &criticTestAdvisor{text: "advice"}
	c, _ := newTestCritic(t, inner, adv)

	for i := 0; i < 3; i++ {
		c.PostToolUse(t.Context(), "Bash", []byte("curl -s http://x/"), []byte("curl: (7) Failed to connect: Connection refused"), false)
	}
	if len(adv.dossiers) != 1 {
		t.Fatalf("结果文本命中失败特征也应计数，实际触发 %d 次", len(adv.dossiers))
	}
}

func TestCTFDisciplineBlockContent(t *testing.T) {
	for _, want := range []string{"502", "150", "50–100", "__LOCAL_OK__", "flag{...}", "不要吞异常"} {
		if !strings.Contains(ctfWorkerDiscipline, want) {
			t.Fatalf("ctfWorkerDiscipline 应包含 %q", want)
		}
	}
}
