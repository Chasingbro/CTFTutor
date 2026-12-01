package db

import (
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/platform"
	"github.com/Chasingbro/ctftutor/platform/align"
	"github.com/Chasingbro/ctftutor/platform/spec"
)

const customSpecV1 = `{
  "spec_version": 1, "key": "my-ctf", "label": "自建", "provenance": "custom",
  "base_url": "https://ctf.example",
  "auth": {"mode": "bearer", "credential_fields": [{"name": "api_token", "secret": true}]},
  "capabilities": {"list_challenges": {"method": "GET", "url": "{{base_url}}/api/c",
     "extract": {"items": "$.data"}}},
  "unsupported": ["list_collections", "container_lifecycle", "scoreboard"],
  "evidence": {"list_challenges": "自建平台文档 §2：GET /api/c 返回 data 数组"}
}`

// 账本必须记住适配器（review finding 2：不能硬编码 ctf2）。
func TestUpsertWritesAdapterKeyIntoPlatformColumn(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })

	acctID, err := d.CreatePlatformAccount("upsert-"+uniqueSuffix(), "agent", "v1:AAAA", "", "", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_accounts WHERE id=$1`, acctID) })

	ch := platform.Challenge{ID: "7", Name: "x"}
	res := align.Result{Fields: map[string]align.Field{}, Status: "aligned", SuiteMode: "single", SubmissionType: "flag"}
	pc, err := d.UpsertPlatformChallenge("ctfd", acctID, "collection", "c-1", ch, res, []byte(`{"id":"7"}`))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_challenges WHERE id=$1`, pc.ID) })

	var platformCol string
	if err := d.QueryRow(`SELECT platform FROM platform_challenges WHERE id=$1`, pc.ID).Scan(&platformCol); err != nil {
		t.Fatal(err)
	}
	if platformCol != "ctfd" || pc.AdapterKey != "ctfd" {
		t.Fatalf("platform 列/AdapterKey 未写对: %q %q", platformCol, pc.AdapterKey)
	}
}

func TestSeedPlatformAdaptersIsIdempotent(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })

	presets, err := spec.PresetFiles()
	if err != nil {
		t.Fatal(err)
	}
	if len(presets) < 5 {
		t.Fatalf("预设少于 5 个: %d", len(presets))
	}
	if err := d.SeedPlatformAdapters(presets); err != nil {
		t.Fatal(err)
	}
	first, err := d.ListPlatformAdapters()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SeedPlatformAdapters(presets); err != nil {
		t.Fatal(err)
	}
	second, _ := d.ListPlatformAdapters()
	if len(first) != len(second) {
		t.Fatalf("重复 seed 产生新行: %d → %d", len(first), len(second))
	}
}

func TestSeedOverwritesPresetButNotCustom(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })

	if err := d.SeedPlatformAdapters(map[string][]byte{"ctfd": []byte(customSpecV1)}); err != nil {
		t.Fatal(err)
	}
	id, err := d.CreatePlatformAdapter("my-ctf", "自建", "custom", "custom", []byte(customSpecV1), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM platform_adapters WHERE id=$1`, id) })

	updated := strings.Replace(customSpecV1, `"label": "自建"`, `"label": "覆盖标记"`, 1)
	if err := d.SeedPlatformAdapters(map[string][]byte{
		"ctfd":   []byte(updated),
		"my-ctf": []byte(updated),
	}); err != nil {
		t.Fatal(err)
	}

	ad, err := d.PlatformAdapterByKey("ctfd")
	if err != nil {
		t.Fatal(err)
	}
	if ad.Kind != "preset" || ad.Label != "覆盖标记" {
		t.Errorf("preset 应被 embed 内容覆盖: %+v", ad)
	}
	cu, err := d.PlatformAdapterByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if cu.Kind != "custom" || cu.Label != "自建" {
		t.Errorf("custom 行不得被 seed 触碰: %+v", cu)
	}
}

func TestDeleteAndProbeBookkeeping(t *testing.T) {
	d := openTestDB(t)
	t.Cleanup(func() { d.Close() })

	id, err := d.CreatePlatformAdapter("tmp-key-"+uniqueSuffix(), "临时", "custom", "custom", []byte(customSpecV1), 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := d.SetPlatformAdapterProbe(id, false, "probe_failed"); err != nil {
		t.Fatal(err)
	}
	ad, _ := d.PlatformAdapterByID(id)
	if ad.Status != "error" || ad.LastErrorCode != "probe_failed" || ad.LastProbeAt == nil {
		t.Fatalf("体检结果未落库: %+v", ad)
	}
	n, err := d.CountAccountsByAdapter(id)
	if err != nil || n != 0 {
		t.Fatalf("CountAccountsByAdapter = %d, %v", n, err)
	}
	if err := d.DeletePlatformAdapter(id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PlatformAdapterByID(id); err == nil {
		t.Fatal("删除后仍可读到")
	}
}
