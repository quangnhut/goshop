package config_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/quangnhut/goshop/internal/platform/config"
)

func TestEnvReportsEveryProblem(t *testing.T) {
	t.Setenv("T_PORT", "abc")
	t.Setenv("T_TTL", "15m")
	t.Setenv("T_LIST", "a, b,,")

	var env config.Env
	env.Required("T_MISSING")
	if got := env.Int("T_PORT", 80); got != 80 {
		t.Errorf("malformed int returned %d, want the default", got)
	}
	if got := env.Duration("T_TTL", 0); got != 15*time.Minute {
		t.Errorf("duration = %v", got)
	}
	if got := env.List("T_LIST"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("list = %v", got)
	}
	if err := env.Err(); err == nil || !strings.Contains(err.Error(), "T_MISSING") || !strings.Contains(err.Error(), "T_PORT") {
		t.Errorf("Err() = %v, want both problems", err)
	}
}

func TestSecretRefusesDevelopmentValues(t *testing.T) {
	t.Setenv("T_SECRET", "dev-only-0123456789")
	for appEnv, ok := range map[string]bool{"": false, "production": false, "development": true} {
		t.Setenv("APP_ENV", appEnv)
		var env config.Env
		env.Secret("T_SECRET")
		if got := env.Err() == nil; got != ok {
			t.Errorf("APP_ENV=%q: accepted = %v, want %v", appEnv, got, ok)
		}
	}
}
