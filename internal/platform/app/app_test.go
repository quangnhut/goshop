package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbes(t *testing.T) {
	h := &Health{}
	ops := opsHandler(h)
	get := func(path string) int {
		rec := httptest.NewRecorder()
		ops.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec.Code
	}
	if got := get("/readyz"); got != http.StatusServiceUnavailable {
		t.Errorf("readyz while starting = %d", got)
	}
	var dbErr error
	h.Ready(map[string]Check{"database": func(context.Context) error { return dbErr }})
	if got := get("/readyz"); got != http.StatusOK {
		t.Errorf("readyz when healthy = %d", got)
	}
	dbErr = errors.New("down")
	if got := get("/readyz"); got != http.StatusServiceUnavailable {
		t.Errorf("readyz with the database down = %d", got)
	}
	if got := get("/healthz"); got != http.StatusOK {
		t.Errorf("healthz must not depend on the database, got %d", got)
	}
}
