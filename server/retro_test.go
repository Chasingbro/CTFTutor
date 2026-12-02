package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Chasingbro/ctftutor/db"
)

// 裁剪契约：每个 attempt 只保留最近 40 条回合，超量必须在 prompt 里出现
// 字面量 truncated；总长度不得超过 64KiB 硬上限（预算 48KiB 先裁回合）。
func TestRenderRetroPromptCaps(t *testing.T) {
	t.Run("回合超量标注截断", func(t *testing.T) {
		turns := make([]string, 0, 60)
		for i := 1; i <= 60; i++ {
			turns = append(turns, fmt.Sprintf("#%d user 回合%d", i, i))
		}
		out := renderRetroPrompt(retroInput{Attempts: []retroAttempt{{
			ID: 1, ItemName: "demo", Status: "failed", Reason: "wrong flag", Turns: turns,
		}}})
		if !strings.Contains(out, "truncated") {
			t.Fatal("超过 40 条回合必须在 prompt 中标注 truncated")
		}
		if !strings.Contains(out, "#60 user") {
			t.Fatal("最近一条回合 #60 应保留")
		}
		if strings.Contains(out, "#1 user") || strings.Contains(out, "#20 user") {
			t.Fatal("最早 20 条回合应被裁掉")
		}
		kept := 0
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "#") && strings.Contains(line, " user ") {
				kept++
			}
		}
		if kept != retroMaxTurns {
			t.Fatalf("保留回合=%d, want %d", kept, retroMaxTurns)
		}
		t.Logf("单尝试 prompt=%d 字节，保留回合=%d", len(out), kept)
	})

	t.Run("超大输入不超过硬上限", func(t *testing.T) {
		long := strings.Repeat("细节", 120) // 240 runes，逐行必被截断
		attempts := make([]retroAttempt, 0, retroMaxAttempts)
		for a := 1; a <= retroMaxAttempts; a++ {
			turns := make([]string, 0, 60)
			for i := 1; i <= 60; i++ {
				turns = append(turns, fmt.Sprintf("#%d assistant 第%d条 %s", i, i, long))
			}
			attempts = append(attempts, retroAttempt{
				ID: int64(a), ItemName: "demo", Status: "failed", Reason: "wrong flag", Turns: turns,
			})
		}
		out := renderRetroPrompt(retroInput{Attempts: attempts})
		if len(out) > retroPromptMaxBytes {
			t.Fatalf("prompt=%d 字节，超过预算 %d", len(out), retroPromptMaxBytes)
		}
		if len(out) > 64*1024 {
			t.Fatalf("prompt=%d 字节，超过 64KiB 硬上限", len(out))
		}
		if !strings.Contains(out, "truncated") {
			t.Fatal("因预算裁剪掉回合时也要标注 truncated")
		}
		kept := 0
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, "#") && strings.Contains(line, " assistant ") {
				kept++
			}
		}
		t.Logf("6 尝试满量输入 prompt=%d 字节（预算 %d、硬上限 %d），保留回合=%d",
			len(out), retroPromptMaxBytes, 64*1024, kept)
	})
}

// 脱敏：回合行、终止原因、诊断都过 tokenPattern/flagPattern。
func TestRenderRetroPromptRedacts(t *testing.T) {
	const hexToken = "deadbeefdeadbeefdeadbeefdeadbeef"
	out := renderRetroPrompt(retroInput{Attempts: []retroAttempt{{
		ID:        7,
		ItemName:  "web-1",
		Status:    "failed",
		Reason:    "提交 flag{reason_secret} 后判错",
		Diagnosis: "题型误判（T）：flag{diagnosis_secret} 出现在诊断里",
		Turns: []string{
			"#1 assistant 拿到 flag{turn_secret}",
			"#2 user Authorization: Bearer " + hexToken,
		},
	}}})
	for _, leaked := range []string{"turn_secret", "reason_secret", "diagnosis_secret", hexToken} {
		if strings.Contains(out, leaked) {
			t.Fatalf("prompt 未脱敏，仍含 %q", leaked)
		}
	}
	if !strings.Contains(out, "已脱敏") {
		t.Fatalf("脱敏后应留有占位标记:\n%s", out)
	}
}

func newRetroTestServer(t *testing.T) *Server {
	t.Helper()
	dsn, err := db.TestDSN()
	if err != nil {
		t.Skipf("test postgres not configured: %v", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	skillDir := t.TempDir()
	writeSkill := func(name, body string) {
		dir := filepath.Join(skillDir, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		md := "---\nname: " + name + "\ndescription: " + name + " skill\n---\n" + body
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(md), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSkill("ctf-web", "web 正文：优先看源码与参数污染")
	writeSkill("ctf-pwn", "pwn 正文：先查保护再找溢出点")
	writeSkill("ctf-crypto", "crypto 正文：先做频率分析")
	s := &Server{ctx: ctx, skillDir: skillDir,
		m: &Manager{pg: pg, dir: t.TempDir(), tasks: map[string]*Task{}}}
	t.Cleanup(func() {
		cancel()
		pg.Close()
	})
	return s
}

// 只收失败/超时尝试，最多 6 条；回合按时间正序且只取最近 40 条；
// 有 task_id 时带确定性诊断；技能名全列，正文只给 ctf-<category> 匹配项。
func TestBuildRetroInputCollectsFailedAttempts(t *testing.T) {
	s := newRetroTestServer(t)
	pg := s.m.pg
	suffix := fmt.Sprint(time.Now().UnixNano())

	var expID, taskID, connID, sessID int64
	if err := pg.QueryRow(`INSERT INTO explorations(goal) VALUES ('retro diagnosis') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO tasks(name,description,goal,exploration_id,mode)
		VALUES ($1,'retro','retro',$2,'solve') RETURNING id`, "retro-"+suffix, expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO agent_connections(label,adapter_kind,command)
		VALUES ($1,'claude-cli','claude -p') RETURNING id`, "retro-"+suffix).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	if err := pg.QueryRow(`INSERT INTO agent_sessions(connection_id,kind,status)
		VALUES ($1,'cli','done') RETURNING id`, connID).Scan(&sessID); err != nil {
		t.Fatal(err)
	}
	var batchID int64
	if err := pg.QueryRow(`INSERT INTO evaluation_batches(title,status,connection_id,runtime_kind,
			max_concurrency,max_attempts,attempt_timeout_seconds,strategy)
		VALUES ('retro-input','completed',$1,'cli',1,1,60,'planner_worker') RETURNING id`, connID).Scan(&batchID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pg.Exec(`DELETE FROM evaluation_batches WHERE id=$1`, batchID)
		_, _ = pg.Exec(`DELETE FROM agent_sessions WHERE id=$1`, sessID)
		_, _ = pg.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID)
		_, _ = pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = pg.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})

	itemID := func(ordinal int, name, category string) int64 {
		var id int64
		if err := pg.QueryRow(`INSERT INTO evaluation_items(batch_id,ordinal,name,status,snapshot)
			VALUES ($1,$2,$3,'failed',$4::jsonb) RETURNING id`,
			batchID, ordinal, name, `{"category":"`+category+`"}`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	webItem := itemID(1, "web-1", "web")
	pwnItem := itemID(2, "pwn-1", "pwn")
	miscItem := itemID(3, "misc-1", "misc")

	attemptID := func(item int64, no int, status, reason string, task, session *int64) int64 {
		var id int64
		if err := pg.QueryRow(`INSERT INTO evaluation_attempts(batch_id,item_id,attempt_no,task_id,session_id,
				status,terminal_reason,started_at,ended_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,now()-interval '60 seconds',now()) RETURNING id`,
			batchID, item, no, task, session, status, reason).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}

	// 通过的尝试不得进入评审输入。
	attemptID(webItem, 1, "passed", "", nil, nil)
	// 5 条填充失败，把失败的尝试推到 7 条以触发「只留最近 6 条」。
	fillers := make([]int64, 0, 5)
	fillers = append(fillers, attemptID(miscItem, 1, "failed", "no checkpoint", nil, nil))
	fillers = append(fillers, attemptID(miscItem, 2, "timeout", "deadline", nil, nil))
	fillers = append(fillers, attemptID(miscItem, 3, "failed", "tool error", nil, nil))
	fillers = append(fillers, attemptID(miscItem, 4, "failed", "wrong flag", nil, nil))
	fillers = append(fillers, attemptID(miscItem, 5, "failed", "wrong flag", nil, nil))

	// 带会话的失败尝试：45 条回合，内容里埋 flag 与 Bearer 令牌。
	const secretFlag = "flag{turn_secret_value}"
	const hexToken = "deadbeefdeadbeefdeadbeefdeadbeef"
	for i := 1; i <= 45; i++ {
		content := fmt.Sprintf("回合%d", i)
		events := []byte("[]")
		if i == 44 {
			events = []byte(`[{"name":"bash","input":"curl -H 'Authorization: Bearer ` + hexToken + `'"},{"name":"probe","error":true}]`)
		}
		if i == 45 {
			content = "拿到 " + secretFlag
		}
		if _, err := pg.Exec(`INSERT INTO agent_session_turns(session_id,role,content,tool_events)
			VALUES ($1,$2,$3,$4)`, sessID, roleForTurn(i), content, events); err != nil {
			t.Fatal(err)
		}
	}
	richID := attemptID(webItem, 2, "failed", "wrong flag", nil, &sessID)
	diagnosedID := attemptID(pwnItem, 1, "timeout", "deadline", &taskID, nil)

	in, err := s.buildRetroInput(db.EvaluationBatch{ID: batchID})
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Attempts) != retroMaxAttempts {
		t.Fatalf("尝试数=%d, want %d", len(in.Attempts), retroMaxAttempts)
	}
	for _, a := range in.Attempts {
		if a.Status != "failed" && a.Status != "timeout" {
			t.Fatalf("应只收失败/超时尝试，出现 %q", a.Status)
		}
	}
	if in.Attempts[0].ID != fillers[1] {
		t.Fatalf("只保留最近 6 条失败尝试：首条=%d, want %d", in.Attempts[0].ID, fillers[1])
	}
	for i := 1; i < len(in.Attempts); i++ {
		if in.Attempts[i-1].ID >= in.Attempts[i].ID {
			t.Fatalf("尝试顺序应稳定递增: %d 之后是 %d", in.Attempts[i-1].ID, in.Attempts[i].ID)
		}
	}

	var rich, diagnosed *retroAttempt
	for i := range in.Attempts {
		switch in.Attempts[i].ID {
		case richID:
			rich = &in.Attempts[i]
		case diagnosedID:
			diagnosed = &in.Attempts[i]
		}
	}
	if rich == nil || diagnosed == nil {
		t.Fatalf("缺少带会话/诊断的尝试: rich=%v diagnosed=%v", rich != nil, diagnosed != nil)
	}
	if rich.ItemName != "web-1" {
		t.Fatalf("题项名=%q, want web-1", rich.ItemName)
	}
	if len(rich.Turns) != retroMaxTurns {
		t.Fatalf("回合数=%d, want %d", len(rich.Turns), retroMaxTurns)
	}
	if !strings.HasPrefix(rich.Turns[0], "#6 ") {
		t.Fatalf("首条回合应为 #6（最近 40 条的最早一条）: %q", rich.Turns[0])
	}
	if !strings.HasPrefix(rich.Turns[len(rich.Turns)-1], "#45 ") {
		t.Fatalf("末条回合应为 #45: %q", rich.Turns[len(rich.Turns)-1])
	}
	if strings.Contains(strings.Join(rich.Turns, "\n"), "turn_secret_value") {
		t.Fatal("回合内容未脱敏")
	}
	joined := strings.Join(rich.Turns, "\n")
	if !strings.Contains(joined, "bash") || !strings.Contains(joined, "probe(error)") {
		t.Fatalf("tool_events 应只保留工具名与 error 标记:\n%s", joined)
	}
	if strings.Contains(joined, "Authorization") || strings.Contains(joined, hexToken) {
		t.Fatalf("tool_events 的入参不应进入回合行:\n%s", joined)
	}
	if rich.Diagnosis != "" {
		t.Fatalf("无 task_id 的尝试不应编造诊断: %q", rich.Diagnosis)
	}
	if !strings.Contains(diagnosed.Diagnosis, "题型误判") {
		t.Fatalf("有 task_id 时应带 coach 诊断: %q", diagnosed.Diagnosis)
	}

	names := map[string]string{}
	for _, sk := range in.Skills {
		names[sk.Name] = sk.Body
	}
	for _, want := range []string{"ctf-web", "ctf-pwn", "ctf-crypto"} {
		if _, ok := names[want]; !ok {
			t.Fatalf("技能 %q 未列出: %v", want, names)
		}
	}
	if !strings.Contains(names["ctf-web"], "web 正文") {
		t.Fatalf("category=web 应带上 ctf-web 正文: %q", names["ctf-web"])
	}
	if names["ctf-crypto"] != "" {
		t.Fatalf("未出现的赛道不应带正文: %q", names["ctf-crypto"])
	}
}

// roleForTurn 让回合角色分布接近真实会话，避免全是同一种角色。
func roleForTurn(i int) string {
	if i%3 == 0 {
		return "assistant"
	}
	return "user"
}
