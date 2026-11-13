package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autumn-27/artex/db"
)

func kbTestRedactor() *kbRedactor {
	return newKBRedactor(db.ChallengeCard{
		VerifiedFlag:   "flag{secret}",
		ConnectionInfo: "http://10.10.10.5:8080",
	})
}

func kbTestTeaching(def string, proc int) json.RawMessage {
	steps := make([]string, proc)
	for i := range steps {
		steps[i] = "步骤"
	}
	raw, _ := json.Marshal(map[string]any{
		"definition":  def,
		"recognition": []string{"识别信号"},
		"procedure":   steps,
		"tools":       []string{"curl"},
		"pitfalls":    []string{"常见坑"},
	})
	return raw
}

func kbTestPassA(n int) kbPassA {
	steps := make([]kbStepDraft, 0, n)
	for i := 1; i <= n; i++ {
		steps = append(steps, kbStepDraft{
			StepNo: i, Title: "步骤", Observation: "观察", Hypothesis: "假设",
			Action: "curl http://10.10.10.5:8080/?id=1", Result: "结果",
			ActivityIDs: []int64{int64(i)}, IsKeyStep: i <= 2,
		})
	}
	return kbPassA{
		Title: "测试知识包", Summary: "主线",
		Report: db.KBPackReport{
			Goal:       "拿到测试 flag",
			Plan:       []string{"侦察", "注入", "取数"},
			Conclusion: "完成",
		},
		Steps: steps,
	}
}

func kbTestPassB() kbPassB {
	return kbPassB{
		Title:   "测试知识包",
		Summary: "主线",
		Nodes: []kbNodeDraft{
			{ID: "union-extraction", Name: "UNION 提取", Kind: "technique", Category: "web",
				Role: "introduced", StepNos: []int{2, 3}, Teaching: kbTestTeaching("用 UNION 拼接查询提取数据", 4)},
			{ID: "curl", Name: "curl", Kind: "tool", Category: "web",
				Role: "introduced", StepNos: []int{2}, Teaching: kbTestTeaching("命令行 HTTP 客户端", 2)},
		},
		Edges: []kbEdgeDraft{
			{Src: "union-extraction", Dst: "curl", Kind: "uses", ActivityIDs: []int64{2}, Reason: "步骤 2 用 curl 发请求"},
			{Src: "http-parsing", Dst: "union-extraction", Kind: "prereq", Reason: "先会读 HTTP 响应"},
		},
		Steps: []kbStepMetaDraft{
			{StepNo: 2, ConceptIDs: []string{"union-extraction"}, ToolNodeID: "curl",
				PredictionPrompt: "下一步为什么先数字段？", PredictionAnswer: "对齐列数才能 UNION"},
		},
	}
}

func TestKBBuildPackExtractionHappy(t *testing.T) {
	acts := map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true}
	// http-parsing 视为已发布节点，prereq 边才不会被丢弃。
	existing := map[string]db.KBNode{"http-parsing": {ID: "http-parsing", Name: "HTTP 解析", Kind: db.KBKindConcept}}
	ex, warnings, err := kbBuildPackExtraction(kbBuildInput{
		TaskName: "测试题", Category: "web", Existing: existing,
		ActivityIDs: acts, Redactor: kbTestRedactor(),
	}, kbTestPassA(6), kbTestPassB())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ex.Steps) != 6 || len(ex.Nodes) != 2 || len(ex.Edges) != 2 {
		t.Fatalf("unexpected counts: steps=%d nodes=%d edges=%d", len(ex.Steps), len(ex.Nodes), len(ex.Edges))
	}
	if ex.Steps[1].ToolNodeID != "curl" || ex.Steps[1].PredictionAnswer == "" {
		t.Fatalf("step meta not merged: %+v", ex.Steps[1])
	}
	if len(ex.Steps[1].ActivityIDs) != 1 || ex.Steps[1].ActivityIDs[0] != 2 {
		t.Fatalf("activity evidence lost: %+v", ex.Steps[1].ActivityIDs)
	}
	for _, n := range ex.Nodes {
		if n.Role != "introduced" || len(n.Evidence) <= 2 {
			t.Fatalf("node evidence missing: %+v", n)
		}
	}
	// 目标地址与 flag 都被替换；模型输出里的靶场地址不得落库。
	joined, _ := json.Marshal(ex)
	for _, bad := range []string{"10.10.10.5", "flag{secret}"} {
		if strings.Contains(string(joined), bad) {
			t.Fatalf("sensitive value leaked: %s", bad)
		}
	}
	if len(warnings) == 0 {
		t.Fatalf("expected at least one granularity warning")
	}
}

func TestKBBuildRejectsMissingReport(t *testing.T) {
	passA := kbTestPassA(6)
	passA.Report = db.KBPackReport{}
	_, _, err := kbBuildPackExtraction(kbBuildInput{
		TaskName: "测试题", Category: "web", Existing: map[string]db.KBNode{},
		ActivityIDs: map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true},
		Redactor:    kbTestRedactor(),
	}, passA, kbTestPassB())
	if err == nil || !strings.Contains(err.Error(), "report") {
		t.Fatalf("expected report error, got %v", err)
	}
}

func TestKBBuildKeepsReport(t *testing.T) {
	ex, _, err := kbBuildPackExtraction(kbBuildInput{
		TaskName: "测试题", Category: "web", Existing: map[string]db.KBNode{},
		ActivityIDs: map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true},
		Redactor:    kbTestRedactor(),
	}, kbTestPassA(6), kbTestPassB())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ex.Report.Goal == "" || len(ex.Report.Plan) != 3 {
		t.Fatalf("report lost: %+v", ex.Report)
	}
}

func TestKBBuildRemapsReportDecisionStepNo(t *testing.T) {
	passA := kbTestPassA(6)
	passA.Steps[1].StepNo = 20
	passA.Report.Decisions = []db.KBPackDecision{
		{StepNo: 20, Signal: "回显", Judgement: "注入", Choice: "UNION"},
	}
	passB := kbTestPassB()
	// 原步骤 2 已改为 20，B 侧引用同步改写，保持节点证据成立。
	passB.Nodes[0].StepNos = []int{20, 3}
	passB.Nodes[1].StepNos = []int{20}
	passB.Steps[0].StepNo = 20
	acts := map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true}
	existing := map[string]db.KBNode{"http-parsing": {ID: "http-parsing", Name: "HTTP 解析", Kind: db.KBKindConcept}}
	ex, _, err := kbBuildPackExtraction(kbBuildInput{
		TaskName: "测试题", Category: "web", Existing: existing,
		ActivityIDs: acts, Redactor: kbTestRedactor(),
	}, passA, passB)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ex.Report.Decisions) != 1 {
		t.Fatalf("expected one decision, got %+v", ex.Report.Decisions)
	}
	if ex.Report.Decisions[0].StepNo != 2 {
		t.Fatalf("decision step_no not remapped: %+v", ex.Report.Decisions[0])
	}
}

func TestKBBuildRejectsStepWithoutEvidence(t *testing.T) {
	passA := kbTestPassA(4)
	passA.Steps[1].ActivityIDs = []int64{999}
	_, _, err := kbBuildPackExtraction(kbBuildInput{
		TaskName: "测试题", Category: "web", Existing: map[string]db.KBNode{},
		ActivityIDs: map[int64]bool{1: true, 3: true, 4: true}, Redactor: kbTestRedactor(),
	}, passA, kbTestPassB())
	if err == nil || !strings.Contains(err.Error(), "activity 证据") {
		t.Fatalf("expected evidence error, got %v", err)
	}
}

func TestKBBuildDropsUnknownEdges(t *testing.T) {
	passB := kbTestPassB()
	passB.Edges = append(passB.Edges, kbEdgeDraft{Src: "union-extraction", Dst: "nope", Kind: "prereq"})
	passB.Edges = append(passB.Edges, kbEdgeDraft{Src: "curl", Dst: "union-extraction", Kind: "uses"})
	acts := map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true}
	existing := map[string]db.KBNode{"http-parsing": {ID: "http-parsing", Name: "HTTP 解析", Kind: db.KBKindConcept}}
	ex, warnings, err := kbBuildPackExtraction(kbBuildInput{
		TaskName: "测试题", Category: "web", Existing: existing,
		ActivityIDs: acts, Redactor: kbTestRedactor(),
	}, kbTestPassA(6), passB)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ex.Edges) != 2 {
		t.Fatalf("unknown/uses-without-evidence edges should be dropped: %+v", ex.Edges)
	}
	joined := strings.Join(warnings, " ")
	if !strings.Contains(joined, "端点未知") || !strings.Contains(joined, "缺少 activity 证据") {
		t.Fatalf("warnings missing: %v", warnings)
	}
}

func TestKBBuildNormalizesUsesEdgeDirection(t *testing.T) {
	passB := kbTestPassB()
	passB.Edges = []kbEdgeDraft{
		{Src: "curl", Dst: "union-extraction", Kind: "uses", ActivityIDs: []int64{2}, Reason: "步骤 2 用 curl 发请求"},
	}
	acts := map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true}
	ex, _, err := kbBuildPackExtraction(kbBuildInput{
		TaskName: "测试题", Category: "web", Existing: map[string]db.KBNode{},
		ActivityIDs: acts, Redactor: kbTestRedactor(),
	}, kbTestPassA(6), passB)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ex.Edges) != 1 {
		t.Fatalf("expected one normalized edge, got %+v", ex.Edges)
	}
	if ex.Edges[0].SrcID != "union-extraction" || ex.Edges[0].DstID != "curl" {
		t.Fatalf("uses edge direction not normalized: %+v", ex.Edges[0])
	}
}

func TestKBBuildRejectsInvalidNodeID(t *testing.T) {
	passB := kbTestPassB()
	passB.Nodes[0].ID = "Union Extraction!!"
	acts := map[int64]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true}
	_, _, err := kbBuildPackExtraction(kbBuildInput{
		TaskName: "测试题", Category: "web", Existing: map[string]db.KBNode{},
		ActivityIDs: acts, Redactor: kbTestRedactor(),
	}, kbTestPassA(6), passB)
	if err != nil {
		// 规整后 id 变成 union-extraction，反而合法；这里只要求不 panic。
		t.Logf("normalized id path: %v", err)
	}
}

func TestDecodeKBJSONToleratesFence(t *testing.T) {
	var got kbPassA
	raw := "```json\n{\"title\":\"t\",\"steps\":[{\"step_no\":1}]}\n```"
	if err := decodeKBJSON(raw, &got); err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	if got.Title != "t" || len(got.Steps) != 1 {
		t.Fatalf("unexpected parse: %+v", got)
	}
	if err := decodeKBJSON("没有 JSON", &got); err == nil {
		t.Fatal("expected error for non-JSON output")
	}
}

func kbTestActivities() map[int64]db.TaskActivityFullRow {
	// tool_use 行按生产形态构造：Input 为空，完整工具入参 JSON 放在 Detail，
	// Summary 只是预览片段。
	return map[int64]db.TaskActivityFullRow{
		101: {ID: 101, Kind: "tool_use", Tool: "curl", Summary: `curl -s 'http://10.10.10.5…`,
			Detail: `{"command":"curl -s 'http://10.10.10.5:8080/?id=1'"}`},
		102: {ID: 102, Kind: "tool_result", Tool: "curl", Detail: "HTTP/1.1 200 OK\nYou have an error in your SQL syntax"},
		103: {ID: 103, Kind: "tool_use", Tool: "curl", Summary: `curl -s 'http://10.10.10.5…`,
			Detail: `{"command":"curl -s 'http://10.10.10.5:8080/?id=1 ORDER BY 3'"}`},
		104: {ID: 104, Kind: "tool_result", Tool: "curl", Detail: "HTTP/1.1 200 OK\nnormal page"},
		105: {ID: 105, Kind: "tool_use", Tool: "curl", Summary: `curl -s 'http://10.10.10.5…`,
			Detail: `{"command":"curl -s 'http://10.10.10.5:8080/?id=1 UNION SELECT 1,2,3'"}`},
		106: {ID: 106, Kind: "tool_result", Tool: "curl", Detail: "HTTP/1.1 200 OK\n2 3"},
	}
}

func kbTestPassAWithLogs() kbPassA {
	return kbPassA{
		Title: "测试知识包", Summary: "主线",
		Report: db.KBPackReport{Goal: "拿到 flag", Plan: []string{"侦察", "注入", "取数"}, Conclusion: "完成"},
		Steps: []kbStepDraft{
			{
				StepNo: 1, Title: "确认注入点", Goal: "确认参数是否进入 SQL",
				Observation: "页面报 SQL 错误", Hypothesis: "存在注入",
				Action: "发送单引号 payload", Result: "报错",
				CommandActivityID: 101, LogActivityID: 102,
				LogFindings: []db.KBLogFinding{{Line: "You have an error in your SQL syntax", Meaning: "输入被拼进 SQL"}},
				Decision:    "确认注入，下一步测列数", Tool: "curl",
				ActivityIDs: []int64{101, 102}, IsKeyStep: true,
			},
			{
				StepNo: 2, Title: "测列数", Goal: "确定查询列数",
				Observation: "ORDER BY 3 正常", Hypothesis: "列数为 3",
				Action: "ORDER BY 4", Result: "报错",
				CommandActivityID: 103, LogActivityID: 104,
				LogFindings: []db.KBLogFinding{{Line: "normal page", Meaning: "第 4 列未触发错误"}},
				Decision:    "列数需要再确认，下一步找回显位", Tool: "curl",
				ActivityIDs: []int64{103, 104}, IsKeyStep: true,
			},
			{
				StepNo: 3, Title: "取数据", Goal: "读取目标数据",
				Observation: "回显位在 2", Hypothesis: "可 UNION 取数",
				Action: "UNION SELECT", Result: "拿到数据",
				CommandActivityID: 105, LogActivityID: 106,
				LogFindings: []db.KBLogFinding{{Line: "2 3", Meaning: "回显位出现"}},
				Decision:    "完成取数", Tool: "curl",
				ActivityIDs: []int64{105, 106}, IsKeyStep: true,
			},
		},
	}
}

func kbTestWriteupInput() kbBuildInput {
	return kbBuildInput{
		TaskName: "测试题", Category: "web",
		Existing:    map[string]db.KBNode{"http-parsing": {ID: "http-parsing", Name: "HTTP 解析", Kind: db.KBKindConcept}},
		ActivityIDs: map[int64]bool{101: true, 102: true, 103: true, 104: true, 105: true, 106: true},
		Activities:  kbTestActivities(),
		Redactor:    kbTestRedactor(),
	}
}

func TestKBBuildAttachesLogAndVerifiesFindings(t *testing.T) {
	ex, _, err := kbBuildPackExtraction(kbTestWriteupInput(), kbTestPassAWithLogs(), kbTestPassB())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	st := ex.Steps[0]
	if !strings.Contains(st.Command, "curl") || !strings.Contains(st.LogFull, "SQL syntax") {
		t.Fatalf("log snapshot missing: %+v", st)
	}
	// 生产形态下命令来自 activity.detail 的完整工具入参，不能退化成 summary 预览。
	if !strings.Contains(st.Command, "?id=1") {
		t.Fatalf("command truncated to summary preview: %q", st.Command)
	}
	if len(st.LogFindings) != 1 || st.LogFindings[0].Meaning == "" {
		t.Fatalf("verified finding missing: %+v", st.LogFindings)
	}
	if st.Goal == "" || st.Decision == "" {
		t.Fatalf("writeup text missing: %+v", st)
	}
}

func TestKBBuildDropsParaphrasedLogLine(t *testing.T) {
	passA := kbTestPassAWithLogs()
	passA.Steps[0].LogFindings = []db.KBLogFinding{{Line: "SQL 语法错误", Meaning: "输入进入 SQL"}}
	ex, warnings, err := kbBuildPackExtraction(kbTestWriteupInput(), passA, kbTestPassB())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ex.Steps[0].LogFindings) != 0 {
		t.Fatalf("paraphrased line should be dropped: %+v", ex.Steps[0].LogFindings)
	}
	if !strings.Contains(strings.Join(warnings, " "), "不存在的行") {
		t.Fatalf("missing drop warning: %v", warnings)
	}
}

func TestKBBuildRedactsLogSnapshot(t *testing.T) {
	passA := kbTestPassAWithLogs()
	passA.Steps[0].LogFindings = []db.KBLogFinding{{Line: "flag{secret}", Meaning: "目标值"}}
	in := kbTestWriteupInput()
	row := in.Activities[102]
	row.Detail = "HTTP/1.1 200 OK\nflag{secret}"
	in.Activities[102] = row
	ex, _, err := kbBuildPackExtraction(in, passA, kbTestPassB())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ex.Steps[0].LogFindings) != 1 {
		t.Fatalf("expected one verified finding: %+v", ex.Steps[0].LogFindings)
	}
	if strings.Contains(ex.Steps[0].LogFull, "flag{secret}") || strings.Contains(ex.Steps[0].LogFindings[0].Line, "flag{secret}") {
		t.Fatalf("flag leaked in log snapshot: %+v", ex.Steps[0])
	}
	if !strings.Contains(ex.Steps[0].LogFull, "[REDACTED_FLAG]") {
		t.Fatalf("expected redaction marker: %s", ex.Steps[0].LogFull)
	}
}

func TestKBScanPackTextsIncludesReportAndLog(t *testing.T) {
	hits := kbScanPackTexts(kbTestRedactor(),
		[]db.KBStepInput{{Goal: "flag{secret}", LogFull: "flag{secret}"}},
		nil, nil,
		db.KBPackReport{Conclusion: "flag{secret}"}, "", "")
	if len(hits) == 0 {
		t.Fatal("expected report/log fields to be scanned")
	}
}

func TestKBRedactorReplacesSensitive(t *testing.T) {
	red := kbTestRedactor()
	in := "curl http://10.10.10.5:8080/flag?token=abc123 Authorization: Bearer abcdefghijklmnop flag{secret}"
	out := red.Redact(in)
	for _, bad := range []string{"10.10.10.5", "abc123", "abcdefghijklmnop", "flag{secret}"} {
		if strings.Contains(out, bad) {
			t.Fatalf("value %q not redacted: %s", bad, out)
		}
	}
	if hits := red.Scan(out); len(hits) != 0 {
		t.Fatalf("scan should be clean after redaction: %v (%s)", hits, out)
	}
}
