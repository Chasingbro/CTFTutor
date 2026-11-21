package db

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// cliBridgeFixture 建一个「外部 CLI 会话写过回合」的最小现场：
// exploration + task + connection + session(kind) + 一条带两个工具事件的回合。
func cliBridgeFixture(t *testing.T, d *DB, sessionKind string) (expID, taskID int64) {
	t.Helper()
	events := []byte(`[{"name":"Bash","input":"{\"command\":\"ls\"}"},{"name":"Read","input":"{\"file_path\":\"a\"}"}]`)
	return cliBridgeFixtureWithEvents(t, d, sessionKind, events)
}

// cliBridgeFixtureWithEvents 同上，但由调用方决定回合里的 tool_events 原文。
func cliBridgeFixtureWithEvents(t *testing.T, d *DB, sessionKind string, events []byte) (expID, taskID int64) {
	t.Helper()
	suffix := uniqueSuffix()
	if err := d.QueryRow(`INSERT INTO explorations(goal) VALUES ('cli bridge fixture') RETURNING id`).Scan(&expID); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`INSERT INTO tasks(name, description, goal, exploration_id, mode)
VALUES ($1,'cli bridge','cli bridge',$2,'solve') RETURNING id`, "cli-bridge-"+suffix, expID).Scan(&taskID); err != nil {
		t.Fatal(err)
	}
	var connID int64
	if err := d.QueryRow(`INSERT INTO agent_connections(label, adapter_kind, command)
VALUES ($1,'custom-cli','fixture-no-spawn') RETURNING id`, "cli-bridge-"+suffix).Scan(&connID); err != nil {
		t.Fatal(err)
	}
	var sessID int64
	if err := d.QueryRow(`INSERT INTO agent_sessions(connection_id, task_id, kind, runtime_kind)
VALUES ($1,$2,$3,'claude') RETURNING id`, connID, taskID, sessionKind).Scan(&sessID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.InsertAgentTurn(sessID, "assistant", "调用工具", events, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM activity WHERE exploration_id=$1`, expID)
		_, _ = d.Exec(`DELETE FROM agent_connections WHERE id=$1`, connID)
		_, _ = d.Exec(`DELETE FROM tasks WHERE id=$1`, taskID)
		_, _ = d.Exec(`DELETE FROM explorations WHERE id=$1`, expID)
	})
	return expID, taskID
}

func countCLIBridgeRows(t *testing.T, d *DB, expID int64) int {
	t.Helper()
	var n int
	if err := d.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1 AND tool_use_id LIKE 'cli:%'`, expID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestImportCLITurnsToActivityIdempotent(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	expID, taskID := cliBridgeFixture(t, d, "cli")

	first, err := d.ImportCLITurnsToActivity(context.Background(), expID, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if first != 2 {
		t.Fatalf("首次导入应为 2 条，得到 %d", first)
	}
	second, err := d.ImportCLITurnsToActivity(context.Background(), expID, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if second != 0 {
		t.Fatalf("重放应导入 0 条，得到 %d", second)
	}
	if n := countCLIBridgeRows(t, d, expID); n != 2 {
		t.Fatalf("投影行数应稳定在 2，得到 %d", n)
	}

	var worker, kind, tool, input, collected string
	if err := d.QueryRow(`SELECT worker, kind, tool, COALESCE(metadata->>'input',''), COALESCE(metadata->>'output_collected','')
FROM activity WHERE exploration_id=$1 AND tool='Bash'`, expID).Scan(&worker, &kind, &tool, &input, &collected); err != nil {
		t.Fatal(err)
	}
	if worker != "cli:claude" || kind != "tool_use" || tool != "Bash" {
		t.Fatalf("投影字段不符: worker=%q kind=%q tool=%q", worker, kind, tool)
	}
	if input == "" || !strings.Contains(input, "ls") {
		t.Fatalf("metadata.input 应保留命令原文，得到 %q", input)
	}
	if collected != "false" {
		t.Fatalf("output_collected 应为 false，得到 %q", collected)
	}
}

func TestImportCLITurnsToActivitySkipsNonCLI(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()
	expID, taskID := cliBridgeFixture(t, d, "chat")

	n, err := d.ImportCLITurnsToActivity(context.Background(), expID, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("非 cli 会话不应投影，得到 %d 条", n)
	}
	if got := countCLIBridgeRows(t, d, expID); got != 0 {
		t.Fatalf("非 cli 会话落了 %d 行", got)
	}
}

// TestImportCLITurnsToActivityBeyondFirstBatch 守一个曾存在的行数上限：
// 导入曾按 ORDER BY ... LIMIT 2000 截断，结果长跑只导入最早的 2000 条、
// 尾部永远进不来，且后续调用反复选中同一批行、冲突后导入 0 条，投影就此冻结。
func TestImportCLITurnsToActivityBeyondFirstBatch(t *testing.T) {
	d := openTestDB(t)
	defer d.Close()

	const total = 2001
	type cliEvent struct {
		Name  string `json:"name"`
		Input string `json:"input"`
	}
	events := make([]cliEvent, 0, total)
	for i := 0; i < total; i++ {
		events = append(events, cliEvent{Name: "Bash", Input: fmt.Sprintf(`{"command":"c%d"}`, i)})
	}
	raw, err := json.Marshal(events)
	if err != nil {
		t.Fatal(err)
	}

	expID, taskID := cliBridgeFixtureWithEvents(t, d, "cli", raw)

	first, err := d.ImportCLITurnsToActivity(context.Background(), expID, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if first != total {
		t.Fatalf("首次导入应覆盖全部 %d 条事件，得到 %d", total, first)
	}

	second, err := d.ImportCLITurnsToActivity(context.Background(), expID, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if second != 0 {
		t.Fatalf("重放应导入 0 条，得到 %d", second)
	}
	if n := countCLIBridgeRows(t, d, expID); n != total {
		t.Fatalf("投影行数应稳定在 %d，得到 %d", total, n)
	}

	var tail int
	if err := d.QueryRow(`SELECT count(*) FROM activity WHERE exploration_id=$1 AND detail LIKE '%c2000%'`, expID).Scan(&tail); err != nil {
		t.Fatal(err)
	}
	if tail != 1 {
		t.Fatalf("批次尾部事件 c2000 应被导入 1 行，得到 %d", tail)
	}
}
