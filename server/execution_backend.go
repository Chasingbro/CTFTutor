package server

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/Chasingbro/ctftutor/db"
)

var (
	errExecutionBackendInvalid     = errors.New("explicit isolated backend required")
	errExecutionBackendUnavailable = errors.New("isolated backend unavailable")
)

// ExecutionBackend is the lifecycle boundary for the trusted manager, not a
// solver. It must not carry database credentials, probe definitions or results.
// U1 defines the contract only; no implementation or dispatch route is enabled.
type ExecutionBackend interface {
	Prepare(context.Context, db.ExecutionEnvironment) (string, error)
	Start(context.Context, db.ExecutionEnvironment) error
	Attach(context.Context, db.ExecutionEnvironment) error
	Stop(context.Context, db.ExecutionEnvironment) error
	Collect(context.Context, db.ExecutionEnvironment) ([]string, error)
	Destroy(context.Context, db.ExecutionEnvironment) (string, error)
	Status(context.Context, db.ExecutionEnvironment) (string, error)
}

func selectExecutionBackend(kind string, available map[string]ExecutionBackend) (ExecutionBackend, error) {
	if kind != "container" && kind != "linux_vm" {
		return nil, errExecutionBackendInvalid
	}
	backend := available[kind]
	if backend == nil {
		return nil, errExecutionBackendUnavailable
	}
	return backend, nil
}

// Preserve resource hiding when U2 exposes the manager boundary.
func executionEnvironmentHTTPStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, sql.ErrNoRows):
		return http.StatusNotFound
	case errors.Is(err, db.ErrExecutionInvalid), errors.Is(err, errExecutionBackendInvalid):
		return http.StatusBadRequest
	case errors.Is(err, db.ErrExecutionFenced), errors.Is(err, db.ErrExecutionConflict), errors.Is(err, db.ErrExecutionTransition):
		return http.StatusConflict
	case errors.Is(err, db.ErrExecutionBackendBlocked), errors.Is(err, errExecutionBackendUnavailable):
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
