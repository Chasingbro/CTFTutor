package db

import "testing"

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
