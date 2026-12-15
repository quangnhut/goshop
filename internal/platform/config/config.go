// Package config reads settings from environment variables and reports every
// problem at once, instead of one per restart.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// devMarker is part of every secret committed for local development.
const devMarker = "dev-only"

// Env collects errors while values are read. Check Err before using them.
type Env struct{ errs []error }

// Err returns every missing or malformed variable.
func (e *Env) Err() error { return errors.Join(e.errs...) }

// Fail records a validation error found by the caller.
func (e *Env) Fail(format string, args ...any) { e.errs = append(e.errs, fmt.Errorf(format, args...)) }

// String returns the variable, or def when it is unset or empty.
func (e *Env) String(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Required returns the variable and records an error when it is missing.
func (e *Env) Required(key string) string {
	v := os.Getenv(key)
	if v == "" {
		e.Fail("%s is required", key)
	}
	return v
}

// Secret is like Required, but refuses the published development secrets unless
// APP_ENV=development, so they can never protect a real deployment.
func (e *Env) Secret(key string) string {
	v := e.Required(key)
	if strings.Contains(v, devMarker) && os.Getenv("APP_ENV") != "development" {
		e.Fail("%s holds a development secret, but APP_ENV is not \"development\"", key)
	}
	return v
}

// Int returns an integer variable.
func (e *Env) Int(key string, def int) int { return parse(e, key, def, strconv.Atoi) }

// Duration returns a duration variable such as "15m".
func (e *Env) Duration(key string, def time.Duration) time.Duration {
	return parse(e, key, def, time.ParseDuration)
}

// List returns a comma-separated variable.
func (e *Env) List(key string) []string {
	var out []string
	for v := range strings.SplitSeq(os.Getenv(key), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parse[T any](e *Env, key string, def T, fn func(string) (T, error)) T {
	raw := os.Getenv(key)
	if raw == "" {
		return def
	}
	v, err := fn(raw)
	if err != nil {
		e.Fail("%s: %w", key, err)
		return def
	}
	return v
}
