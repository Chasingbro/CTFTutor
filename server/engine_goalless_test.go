package server

import "testing"

func TestGoallessFinalizeAllowed(t *testing.T) {
	if goallessFinalizeAllowed(taskLifecycleState{Status: "created"}) {
		t.Fatal("never-dispatched created task must not be finalized as done")
	}
	if !goallessFinalizeAllowed(taskLifecycleState{Status: "created", FirstRunAt: 1}) {
		t.Fatal("task that has run may finalize")
	}
	if !goallessFinalizeAllowed(taskLifecycleState{Status: "running"}) {
		t.Fatal("running task may finalize")
	}
}

func TestShouldRestoreRuntime(t *testing.T) {
	cases := []struct {
		lc   taskLifecycleState
		want bool
	}{
		{taskLifecycleState{Status: "created"}, false},
		{taskLifecycleState{Status: "created", FirstRunAt: 1}, true},
		{taskLifecycleState{Status: "running"}, true},
		{taskLifecycleState{Status: "running", Paused: true}, true},
		{taskLifecycleState{Status: "running", Queued: true}, false},
		{taskLifecycleState{Status: "done"}, false},
	}
	for _, c := range cases {
		if got := shouldRestoreRuntime(c.lc); got != c.want {
			t.Errorf("%+v => %v want %v", c.lc, got, c.want)
		}
	}
}
