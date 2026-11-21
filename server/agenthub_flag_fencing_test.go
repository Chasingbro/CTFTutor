package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

// A captured session represents submit_flag after token authentication but before
// the probe and evidence write. Mutations below commit before that write.
func TestAgentFlagFencing(t *testing.T) {
	for _, mutation := range []string{"live", "canceled", "expired", "epoch", "owner", "no_lease", "no_owner", "failed"} {
		t.Run(mutation, func(t *testing.T) {
			s, _ := newCTFTestServer(t)
			flag := "flag{fencing}"
			taskID := mustParseInt64(seedDispatchChallenge(t, s, flag))
			connID, err := s.m.pg.CreateAgentConnection(db.AgentConnUpsert{Label: "fencing-" + serverUniqueSuffix(), AdapterKind: "claude-cli", Command: "unused"})
			if err != nil {
				t.Fatal(err)
			}
			id, err := s.m.pg.AdmitCLIRun(db.AdmitCLIRunReq{ConnID: connID, TaskID: taskID, Kind: "cli", Owner: "server:fencing"})
			if err != nil {
				t.Fatal(err)
			}
			captured, err := s.m.pg.AgentSessionByID(id)
			if err != nil {
				t.Fatal(err)
			}
			queries := map[string]string{
				"canceled": "status='canceled'", "expired": "lease_expires_at=now()-interval '1 second'",
				"epoch": "lease_epoch=lease_epoch+1", "owner": "execution_owner='server:other'",
				"no_lease": "lease_expires_at=NULL", "no_owner": "execution_owner=''", "failed": "status='failed'",
			}
			if change := queries[mutation]; change != "" {
				if _, err := s.m.pg.Exec(`UPDATE agent_sessions SET `+change+` WHERE id=$1`, id); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.m.pg.AgentSessionByID(id)
			if err != nil {
				t.Fatal(err)
			}
			verdict, bad := s.agentSubmitFlag(captured, json.RawMessage(`{"flag":"`+flag+`"}`))
			if bad {
				t.Fatal("unexpected tool error")
			}
			after, err := s.m.pg.AgentSessionByID(id)
			if err != nil {
				t.Fatal(err)
			}
			card, _, _, err := s.m.pg.TaskChallengeMeta(taskID)
			if err != nil {
				t.Fatal(err)
			}
			if mutation != "live" && card.VerifiedFlag != "" {
				t.Error("rejected flag polluted task verified flag")
			}
			if mutation == "live" {
				if !strings.Contains(verdict, `"matched"`) || after.Status != "done" || after.FlagProbeID == nil || after.FlagCandidate != flag {
					t.Fatal("live candidate was not saved atomically")
				}
			} else {
				if strings.Contains(verdict, `"matched"`) || after.Status != before.Status || after.FlagProbeID != nil || after.FlagCandidate != "" {
					t.Errorf("stale flag write accepted: mutation=%s status=%s evidence=%v verdict=%s", mutation, after.Status, after.FlagProbeID != nil, verdict)
				}
			}
		})
	}
}

func TestAgentFlagFencingStopIntent(t *testing.T) {
	for _, backend := range []string{"connector", "isolated"} {
		t.Run(backend, func(t *testing.T) {
			var s *Server
			var captured db.AgentSession
			var flag string
			if backend == "isolated" {
				srv, f, run := claimedPolicyRun(t)
				s = srv
				var err error
				captured, err = s.m.pg.AgentSessionByID(run.SessionID)
				if err != nil {
					t.Fatal(err)
				}
				flag = "flag{u6-isolated}"
				if _, err := s.m.pg.RequestExecutorRunStop(f.ConnectorID, run.SessionID, run.Epoch, "canceled", "user_canceled"); err != nil {
					t.Fatal(err)
				}
			} else {
				s, _ = newCTFTestServer(t)
				f := seedConnectorRunFixture(t, s, "flag{fencing-stop}", 0)
				code, out := f.dispatch(t, s)
				if code != 200 {
					t.Fatal("dispatch failed")
				}
				run, _ := f.claim(t, s)
				if run == nil {
					t.Fatal("claim failed")
				}
				var err error
				captured, err = s.m.pg.AgentSessionByID(dispatchSessionID(t, out))
				if err != nil {
					t.Fatal(err)
				}
				flag = f.Flag
				if _, _, err := s.m.pg.RequestConnectorRunStop(f.ConnectorID, captured.CreatedBy, captured.ID, captured.LeaseEpoch, "canceled", "user_canceled"); err != nil {
					t.Fatal(err)
				}
			}
			verdict, bad := s.agentSubmitFlag(captured, json.RawMessage(fmt.Sprintf(`{"flag":%q}`, flag)))
			if bad {
				t.Fatal("unexpected tool error")
			}
			after, err := s.m.pg.AgentSessionByID(captured.ID)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(verdict, `"matched"`) || after.Status == "done" || after.FlagProbeID != nil || after.FlagCandidate != "" {
				t.Errorf("committed stop intent overridden: status=%s evidence=%v verdict=%s", after.Status, after.FlagProbeID != nil, verdict)
			}
			task, err := s.m.pg.GetTask(*captured.TaskID)
			if err != nil {
				t.Fatal(err)
			}
			if task.Status == "done" {
				t.Error("rejected flag settled task")
			}
		})
	}
}
