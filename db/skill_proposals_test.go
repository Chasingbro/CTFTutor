package db

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestSkillProposalLifecycle(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	var ownerID int64
	if err := d.QueryRow(`INSERT INTO users(username) VALUES ('sp-'||$1) RETURNING id`,
		uniqueSuffix()).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	batchID := seedEvalBatch(t, d, "completed", 1, 1)
	defer dropEvalBatch(t, d, batchID)

	id, err := d.CreateSkillProposal(ownerID, batchID, []byte(`{"pattern":"上传题未确认解析"}`), "ctf-web", "- 先确认写入目录可执行。")
	if err != nil || id == 0 {
		t.Fatalf("CreateSkillProposal = %d, %v", id, err)
	}
	list, err := d.ListSkillProposals(ownerID, &batchID)
	if err != nil || len(list) != 1 || list[0].Status != "proposed" {
		t.Fatalf("列表异常: %+v, %v", list, err)
	}
	if ok, err := d.SetSkillProposalState(id, "verified", "", nil); err != nil || ok {
		t.Fatalf("proposed→verified 应被拒绝, got %v, %v", ok, err)
	}
	if ok, err := d.SetSkillProposalState(id, "applied", "", nil); err != nil || !ok {
		t.Fatalf("proposed→applied 失败: %v, %v", ok, err)
	}
	if ok, err := d.SetSkillProposalState(id, "reverted", "holdout 回归", nil); err != nil || !ok {
		t.Fatalf("applied→reverted 失败: %v, %v", ok, err)
	}
}

// 路由层靠 (nil,nil) 区分「不存在」与查询失败，这里锁住这个契约。
func TestSkillProposalByID(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	var ownerID int64
	if err := d.QueryRow(`INSERT INTO users(username) VALUES ('sp-'||$1) RETURNING id`,
		uniqueSuffix()).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	batchID := seedEvalBatch(t, d, "completed", 1, 1)
	defer dropEvalBatch(t, d, batchID)

	id, err := d.CreateSkillProposal(ownerID, batchID, []byte(`{"pattern":"x"}`), "ctf-web", "- patch")
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.SkillProposalByID(id)
	if err != nil || got == nil || got.BatchID != batchID || got.Skill != "ctf-web" ||
		got.OwnerID == nil || *got.OwnerID != ownerID || string(got.Finding) == "" {
		t.Fatalf("SkillProposalByID = %+v, %v", got, err)
	}
	missing, err := d.SkillProposalByID(id + 1_000_000)
	if err != nil || missing != nil {
		t.Fatalf("不存在的提案应返回 (nil,nil), got %+v, %v", missing, err)
	}
}

// 批量落库必须原子：全部成功或一条都不落。复盘入口靠「批次已有提案」判幂等，
// 部分落库会让重试只看到残缺集合，缺席的 finding 就永久不可见。
func TestCreateSkillProposals(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	var ownerID int64
	if err := d.QueryRow(`INSERT INTO users(username) VALUES ('sp-batch-'||$1) RETURNING id`,
		uniqueSuffix()).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	batchID := seedEvalBatch(t, d, "completed", 1, 1)
	defer dropEvalBatch(t, d, batchID)

	items := []SkillProposalReq{
		{Finding: json.RawMessage(`{"pattern":"第一条"}`), Skill: "ctf-web", Patch: "- a"},
		{Finding: json.RawMessage(`{"pattern":"第二条"}`), Skill: "ctf-pwn", Patch: "- b"},
		{Finding: json.RawMessage(`{"pattern":"第三条"}`), Skill: "ctf-crypto", Patch: "- c"},
	}
	ids, err := d.CreateSkillProposals(ownerID, batchID, items)
	if err != nil || len(ids) != len(items) {
		t.Fatalf("CreateSkillProposals = %v, %v", ids, err)
	}
	for i := 1; i < len(ids); i++ {
		if ids[i] <= ids[i-1] {
			t.Fatalf("id 未按插入顺序递增: %v", ids)
		}
	}
	for i, id := range ids {
		p, err := d.SkillProposalByID(id)
		if err != nil || p == nil {
			t.Fatalf("第 %d 条不可见: %+v, %v", i, p, err)
		}
		if p.Skill != items[i].Skill || p.Patch != items[i].Patch || p.BatchID != batchID ||
			p.OwnerID == nil || *p.OwnerID != ownerID || p.Status != "proposed" {
			t.Fatalf("第 %d 条字段不符: %+v", i, *p)
		}
	}
	if list, err := d.ListSkillProposals(ownerID, &batchID); err != nil || len(list) != len(items) {
		t.Fatalf("批量落库后列表数异常: %d, %v", len(list), err)
	}
	if empty, err := d.CreateSkillProposals(ownerID, batchID, nil); err != nil || len(empty) != 0 {
		t.Fatalf("空输入应返回空切片: %v, %v", empty, err)
	}

	// 第二行的 finding 不是合法 JSON：语句在事务中途失败，第一行必须一起回滚。
	// 用 SQLSTATE 22P02 锁住失败点确实落在第二行，否则「零行」可能只是第一行就没写。
	bad := []SkillProposalReq{
		{Finding: json.RawMessage(`{"pattern":"会被回滚"}`), Skill: "ctf-web", Patch: "- a"},
		{Finding: json.RawMessage(`not-json`), Skill: "ctf-web", Patch: "- b"},
		{Finding: json.RawMessage(`{"pattern":"永远到不了"}`), Skill: "ctf-web", Patch: "- c"},
	}
	gotIDs, err := d.CreateSkillProposals(ownerID, batchID, bad)
	if err == nil || gotIDs != nil {
		t.Fatalf("非法 finding 应报错且不返回 id: %v, %v", gotIDs, err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "22P02" {
		t.Fatalf("失败点应落在第二行的 JSON 解析: %v", err)
	}
	if after, err := d.ListSkillProposals(ownerID, &batchID); err != nil || len(after) != len(items) {
		t.Fatalf("失败事务留下了部分行: 数=%d, err=%v", len(after), err)
	}
}

// 批量落库支持 rejected 变体：status 与 reject_reason 原样写入，空 status 仍是 proposed。
// 复盘入口靠这一路径把「门禁拒绝」留痕，重试才不必再调一次模型。
func TestCreateSkillProposalsRejected(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	var ownerID int64
	if err := d.QueryRow(`INSERT INTO users(username) VALUES ('sp-rej-'||$1) RETURNING id`,
		uniqueSuffix()).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	batchID := seedEvalBatch(t, d, "completed", 1, 1)
	defer dropEvalBatch(t, d, batchID)

	const reason = "gate_sensitive_content: patch 含 flag 明文"
	items := []SkillProposalReq{
		{Finding: json.RawMessage(`{"pattern":"通过门禁的一条"}`), Skill: "ctf-web", Patch: "- a"},
		{Finding: json.RawMessage(`{"pattern":"被门禁拒绝的一条"}`), Skill: "ctf-nope", Patch: "- b",
			Status: SkillProposalRejected, RejectReason: reason},
	}
	ids, err := d.CreateSkillProposals(ownerID, batchID, items)
	if err != nil || len(ids) != 2 {
		t.Fatalf("CreateSkillProposals = %v, %v", ids, err)
	}
	kept, err := d.SkillProposalByID(ids[0])
	if err != nil || kept == nil || kept.Status != SkillProposalProposed || kept.RejectReason != "" {
		t.Fatalf("空 status 应落 proposed 且无原因: %+v, %v", kept, err)
	}
	dropped, err := d.SkillProposalByID(ids[1])
	if err != nil || dropped == nil || dropped.Status != SkillProposalRejected || dropped.RejectReason != reason {
		t.Fatalf("rejected 行字段不符: %+v, %v", dropped, err)
	}
	if dropped.Skill != "ctf-nope" || dropped.Patch != "- b" {
		t.Fatalf("rejected 行丢了技能或补丁: %+v", dropped)
	}
}
