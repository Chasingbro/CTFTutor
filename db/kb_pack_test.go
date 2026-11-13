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
