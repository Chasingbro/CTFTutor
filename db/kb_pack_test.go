package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestKBPackLifecycle(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	suffix := uniqueSuffix()

	var expID int64
	if err := d.QueryRow(`INSERT INTO explorations(goal) VALUES ('kb pack test') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.QueryRow(`INSERT INTO tasks(name, description, goal, exploration_id, mode)
VALUES ($1,'kb test','kb test',$2,'solve') RETURNING id`, "kb-"+suffix, expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})

	p, err := d.CreateKBPack(taskID, expID, "test-model", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != KBPackExtracting || p.Version != 1 {
		t.Fatalf("unexpected pack: %+v", p)
	}

	conceptID := "kb-test-concept-" + suffix
	toolID := "kb-test-tool-" + suffix
	mkTeaching := func(def string) json.RawMessage {
		raw, _ := json.Marshal(NormalizeKBTeaching(KBTeaching{
			Definition:  def,
			Recognition: []string{"识别信号"},
			Procedure:   []string{"一步", "两步", "三步"},
			Pitfalls:    []string{"一个坑"},
			Tools:       []string{toolID},
		}))
		return raw
	}
	err = d.SaveKBPackExtraction(p.ID, KBPackExtraction{
		Title:   "测试知识包",
		Summary: "一句话摘要",
		Report: KBPackReport{
			Goal:       "拿到测试 flag",
			Plan:       []string{"侦察", "注入", "取数"},
			Conclusion: "完成",
		},
		Steps: []KBStepInput{{
			StepNo: 1, Title: "第一步", Observation: "观察到", Hypothesis: "假设",
			Action: "执行", Result: "结果", ToolNodeID: toolID,
			ConceptIDs: []string{conceptID}, ActivityIDs: []int64{101, 102},
			IsKeyStep: true, PredictionPrompt: "下一步？", PredictionAnswer: "先确认回显位",
			Goal:         "确认注入点",
			Command:      "curl http://10.10.10.5:8080/?id=1",
			LogFull:      "HTTP/1.1 200 OK\nSQL syntax error",
			LogTruncated: false,
			LogFindings:  []KBLogFinding{{Line: "SQL syntax error", Meaning: "输入进入 SQL"}},
			Decision:     "确认注入点，下一步测列数",
		}},
		Nodes: []KBNodeInput{
			{Node: KBNode{ID: conceptID, Name: "测试概念", Category: "web", Kind: KBKindTechnique,
				Aliases: []string{"test-concept"}, Teaching: mkTeaching("测试概念定义")},
				StepNos: []int{1}},
			{Node: KBNode{ID: toolID, Name: "测试工具", Category: "web", Kind: KBKindTool,
				Teaching: mkTeaching("测试工具定义")}, StepNos: []int{1}},
		},
		Edges: []KBEdgeInput{{SrcID: conceptID, DstID: toolID, Kind: "uses",
			Evidence: json.RawMessage(`{"activity_ids":[101]}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}

	detail, err := d.GetKBPackDetail(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Pack.Status != KBPackReview {
		t.Fatalf("pack status = %s, want review", detail.Pack.Status)
	}
	if len(detail.Steps) != 1 || len(detail.Nodes) != 2 || len(detail.Edges) != 1 {
		t.Fatalf("detail counts steps=%d nodes=%d edges=%d", len(detail.Steps), len(detail.Nodes), len(detail.Edges))
	}
	if detail.Steps[0].ConceptIDs[0] != conceptID || detail.Steps[0].ActivityIDs[1] != 102 {
		t.Fatalf("step arrays not round-tripped: %+v", detail.Steps[0])
	}
	if detail.Nodes[0].Kind != KBKindTechnique && detail.Nodes[1].Kind != KBKindTechnique {
		t.Fatalf("node kinds not round-tripped: %+v", detail.Nodes)
	}

	report := ParseKBPackReport(detail.Pack.Report)
	if report.Goal != "拿到测试 flag" || len(report.Plan) != 3 {
		t.Fatalf("report not round-tripped: %+v", report)
	}
	st := detail.Steps[0]
	if st.Goal != "确认注入点" || !strings.Contains(st.LogFull, "SQL syntax error") {
		t.Fatalf("step writeup fields not round-tripped: %+v", st)
	}
	if len(st.LogFindings) != 1 || st.LogFindings[0].Meaning != "输入进入 SQL" || st.Decision == "" {
		t.Fatalf("log findings not round-tripped: %+v", st)
	}

	if err := d.ReviewKBPack(p.ID, "publish", "ok", 0); err != nil {
		t.Fatal(err)
	}
	pub, err := d.GetKBPack(p.ID)
	if err != nil || pub.Status != KBPackPublished || pub.PublishedAt == nil {
		t.Fatalf("pack not published: %+v err=%v", pub, err)
	}
	n, err := d.GetKBNode(conceptID)
	if err != nil || n.Status != KBStatusPublished {
		t.Fatalf("node not published: %+v err=%v", n, err)
	}
	e, err := d.GetKBEdge(conceptID, toolID, "uses")
	if err != nil || e == nil || e.Status != "published" {
		t.Fatalf("edge not published: %+v err=%v", e, err)
	}
	examples, err := d.ListKBNodeExamples(conceptID, 10)
	if err != nil || len(examples) != 1 || examples[0].StepNo != 1 {
		t.Fatalf("node examples = %+v err=%v", examples, err)
	}
}

// TestUpdateKBPackContentWriteupRoundTrip 固定审阅页保存后的 writeup 字段往返：
// 六个 writeup 字段与 activity 编号经 UpdateKBPackContent 写回后必须原样读回。
func TestUpdateKBPackContentWriteupRoundTrip(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	suffix := uniqueSuffix()

	var expID int64
	if err := d.QueryRow(`INSERT INTO explorations(goal) VALUES ('kb update test') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	var taskID int64
	if err := d.QueryRow(`INSERT INTO tasks(name, description, goal, exploration_id, mode)
VALUES ($1,'kb update test','kb update test',$2,'solve') RETURNING id`, "kb-update-"+suffix, expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})

	p, err := d.CreateKBPack(taskID, expID, "test-model", "kb-extract-v2")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SaveKBPackExtraction(p.ID, KBPackExtraction{
		Title:   "测试知识包",
		Summary: "一句话摘要",
		Report:  KBPackReport{Goal: "拿到测试 flag", Plan: []string{"侦察", "注入", "取数"}, Conclusion: "完成"},
		Steps: []KBStepInput{{
			StepNo: 1, Title: "原始步骤", ActivityIDs: []int64{101},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	findings := []KBLogFinding{{Line: "SQL syntax error", Meaning: "输入进入 SQL"}}
	step := KBStepInput{
		StepNo:       1,
		Title:        "确认注入点",
		ActivityIDs:  []int64{101, 102},
		Goal:         "确认参数进入 SQL",
		Command:      "curl -s 'http://[TARGET]/?id=1'",
		LogFull:      "HTTP/1.1 200 OK\nYou have an error in your SQL syntax",
		LogTruncated: true,
		LogFindings:  findings,
		Decision:     "确认注入，下一步测列数",
	}
	if err := d.UpdateKBPackContent(p.ID, "更新后的标题", "更新后的摘要", []KBStepInput{step}); err != nil {
		t.Fatal(err)
	}

	detail, err := d.GetKBPackDetail(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Pack.Title != "更新后的标题" || detail.Pack.Summary != "更新后的摘要" {
		t.Fatalf("pack header not updated: %+v", detail.Pack)
	}
	if len(detail.Steps) != 1 {
		t.Fatalf("step count = %d, want 1", len(detail.Steps))
	}
	got := detail.Steps[0]
	if got.Goal != step.Goal || got.Command != step.Command || got.LogFull != step.LogFull {
		t.Fatalf("goal/command/log_full not round-tripped: %+v", got)
	}
	if !got.LogTruncated || got.Decision != step.Decision {
		t.Fatalf("log_truncated/decision not round-tripped: %+v", got)
	}
	if len(got.LogFindings) != 1 || got.LogFindings[0].Line != findings[0].Line || got.LogFindings[0].Meaning != findings[0].Meaning {
		t.Fatalf("log_findings not round-tripped: %+v", got.LogFindings)
	}
	if len(got.ActivityIDs) != 2 || got.ActivityIDs[0] != 101 || got.ActivityIDs[1] != 102 {
		t.Fatalf("activity ids not round-tripped: %+v", got.ActivityIDs)
	}
}
