package executor

import (
	"context"
	"testing"
)

func TestFixtureRuntimeRefusesUnconfirmedCleanup(t *testing.T) {
	f := &FixtureRuntime{evidence: map[string]string{"run-1": "cleanup=unconfirmed"}}
	if _, err := f.Clean(context.Background(), RunStartPayload{RunID: "run-1"}); err == nil {
		t.Fatal("unconfirmed cleanup accepted")
	}
	f.evidence["run-1"] = "container=absent network=absent"
	if _, err := f.Clean(context.Background(), RunStartPayload{RunID: "run-1"}); err != nil {
		t.Fatal(err)
	}
}
