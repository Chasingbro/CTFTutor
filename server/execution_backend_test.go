package server

import (
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/Chasingbro/ctftutor/db"
)

type selectionBackend struct{ ExecutionBackend }

func TestExecutionBackendSelection(t *testing.T) {
	for _, backend := range []string{"container", "linux_vm"} {
		got, err := selectExecutionBackend(backend, nil)
		if got != nil || !errors.Is(err, errExecutionBackendUnavailable) {
			t.Fatalf("%s must not fall back: %v", backend, err)
		}
		impl := &selectionBackend{}
		got, err = selectExecutionBackend(backend, map[string]ExecutionBackend{backend: impl})
		if err != nil || got != impl {
			t.Fatalf("explicit selection: %v", err)
		}
	}
	for _, backend := range []string{"", "unknown", "server_local", "windows_connector"} {
		if _, err := selectExecutionBackend(backend, nil); !errors.Is(err, errExecutionBackendInvalid) {
			t.Fatalf("%q accepted: %v", backend, err)
		}
	}
}

func TestExecutionEnvironmentNotFoundSemantics(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
	}{
		{nil, http.StatusOK}, {sql.ErrNoRows, http.StatusNotFound}, {db.ErrExecutionInvalid, http.StatusBadRequest},
		{db.ErrExecutionFenced, http.StatusConflict}, {db.ErrExecutionConflict, http.StatusConflict},
		{db.ErrExecutionTransition, http.StatusConflict}, {db.ErrExecutionBackendBlocked, http.StatusServiceUnavailable},
		{errExecutionBackendUnavailable, http.StatusServiceUnavailable}, {errExecutionBackendInvalid, http.StatusBadRequest},
		{errors.New("database unavailable"), http.StatusInternalServerError},
	} {
		if got := executionEnvironmentHTTPStatus(tc.err); got != tc.status {
			t.Fatalf("%v: status %d", tc.err, got)
		}
	}
}
