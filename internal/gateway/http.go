package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-playground/validator/v10"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/quangnhut/goshop/internal/platform/apperr"
)

const (
	maxBody      = 1 << 20
	defaultLimit = 20
	maxLimit     = 100
	maxPage      = 10_000
	maxPrice     = 1_000_000_000_000
	// statusClientClosed is nginx's code for a client that did not wait. It only
	// ever appears in logs and metrics.
	statusClientClosed = 499
)

var (
	errRouteNotFound = apperr.New(codes.NotFound, "ROUTE_NOT_FOUND", "no such endpoint")
	errUnauthorized  = apperr.New(codes.Unauthenticated, "UNAUTHENTICATED", "a valid access token is required")
	errForbidden     = apperr.New(codes.PermissionDenied, "FORBIDDEN", "admin role required")
	errRateLimited   = apperr.New(codes.ResourceExhausted, "RATE_LIMITED", "too many attempts, try again later")
)

// ErrorResponse is the body of every error.
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// ErrorBody describes what went wrong.
type ErrorBody struct {
	Code      string            `json:"code" example:"INSUFFICIENT_STOCK"` // stable, safe to switch on
	Message   string            `json:"message" example:"not enough stock"`
	Fields    map[string]string `json:"fields,omitempty"` // problems by input field
	RequestID string            `json:"request_id"`
}

// Page is one page of a list.
type Page[T any] struct {
	Data  []T   `json:"data"`
	Page  int32 `json:"page"`
	Limit int32 `json:"limit"`
	Total int64 `json:"total"`
}

// invalidInput is a 400 that names the offending fields.
type invalidInput map[string]string

func (invalidInput) Error() string { return "invalid input" }

var (
	validSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	validate  = newValidator()
)

func newValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.RegisterTagNameFunc(func(f reflect.StructField) string { // report JSON names
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		return name
	})
	if err := v.RegisterValidation("slug", func(f validator.FieldLevel) bool {
		return validSlug.MatchString(f.Field().String())
	}); err != nil {
		panic(err) // only possible with an empty tag
	}
	return v
}

// decode reads and validates a JSON body.
func decode[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var v T
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		return v, apperr.Invalid("malformed JSON body: " + describe(err))
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return v, apperr.Invalid("body must hold a single JSON object")
	}
	return v, check(v)
}

// describe keeps Go type names out of the message.
func describe(err error) string {
	if t, ok := errors.AsType[*json.UnmarshalTypeError](err); ok {
		return fmt.Sprintf("wrong type for %q", t.Field)
	}
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return "body is too large"
	}
	if errors.Is(err, io.EOF) {
		return "body is empty"
	}
	return strings.TrimPrefix(err.Error(), "json: ")
}

func check(v any) error {
	err := validate.Struct(v)
	if err == nil {
		return nil
	}
	verrs, ok := errors.AsType[validator.ValidationErrors](err)
	if !ok {
		return err
	}
	out := invalidInput{}
	for _, e := range verrs {
		_, field, _ := strings.Cut(e.Namespace(), ".")
		msg := "failed rule " + e.Tag()
		if e.Param() != "" {
			msg += "=" + e.Param()
		}
		out[field] = msg
	}
	return out
}

// pathID returns the {id} path value.
func pathID(r *http.Request) (string, error) {
	id := r.PathValue("id")
	if validate.Var(id, "uuid") != nil {
		return "", invalidInput{"id": "must be a UUID"}
	}
	return id, nil
}

// query reads typed query parameters and collects every problem.
type query struct {
	values url.Values
	errs   invalidInput
}

func newQuery(r *http.Request) *query { return &query{values: r.URL.Query(), errs: invalidInput{}} }

func (q *query) err() error {
	if len(q.errs) == 0 {
		return nil
	}
	return q.errs
}

func (q *query) int(name string, lo, hi int64) *int64 {
	raw := q.values.Get(name)
	if raw == "" {
		return nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < lo || n > hi {
		q.errs[name] = fmt.Sprintf("must be an integer from %d to %d", lo, hi)
		return nil
	}
	return &n
}

func (q *query) string(name string, maxLen int) *string {
	raw := q.values.Get(name)
	if raw == "" {
		return nil
	}
	if len(raw) > maxLen {
		q.errs[name] = fmt.Sprintf("must be at most %d bytes", maxLen)
	}
	return &raw
}

func (q *query) page() (page, limit int32) {
	page, limit = 1, defaultLimit
	if n := q.int("page", 1, maxPage); n != nil {
		page = int32(*n) //nolint:gosec // bounded by maxPage
	}
	if n := q.int("limit", 1, maxLimit); n != nil {
		limit = int32(*n) //nolint:gosec // bounded by maxLimit
	}
	return page, limit
}

func writeJSON(w http.ResponseWriter, code int, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(raw) // the client may be gone; there is nobody left to tell
	return nil
}

// writeError is the only place that turns errors into responses. Only errors that were raised
// on purpose are shown; anything else is logged and hidden.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	code, body := http.StatusInternalServerError, ErrorBody{Code: "INTERNAL", Message: "something went wrong"}
	if fields, ok := errors.AsType[invalidInput](err); ok {
		code, body = http.StatusBadRequest, ErrorBody{Code: "INVALID_ARGUMENT", Message: "some fields are invalid", Fields: fields}
	} else if e, ok := errors.AsType[*apperr.Error](err); ok {
		code, body = httpStatus(e.Code), ErrorBody{Code: e.Reason, Message: e.Message}
	} else {
		switch status.Code(err) {
		case codes.Unavailable:
			code, body = http.StatusServiceUnavailable, ErrorBody{Code: "UNAVAILABLE", Message: "service is temporarily unavailable"}
		case codes.DeadlineExceeded:
			code, body = http.StatusGatewayTimeout, ErrorBody{Code: "TIMEOUT", Message: "the request took too long"}
		case codes.Canceled:
			code = statusClientClosed
		}
	}
	if code >= http.StatusInternalServerError {
		slog.ErrorContext(r.Context(), "request failed", "error", err, "request_id", requestID(r.Context()))
	}
	body.RequestID = requestID(r.Context())
	_ = writeJSON(w, code, ErrorResponse{body})
}

func httpStatus(c codes.Code) int {
	switch c {
	case codes.InvalidArgument:
		return http.StatusBadRequest
	case codes.Unauthenticated:
		return http.StatusUnauthorized
	case codes.PermissionDenied:
		return http.StatusForbidden
	case codes.NotFound:
		return http.StatusNotFound
	case codes.AlreadyExists, codes.FailedPrecondition, codes.Aborted:
		return http.StatusConflict
	case codes.ResourceExhausted:
		return http.StatusTooManyRequests
	}
	return http.StatusInternalServerError
}
