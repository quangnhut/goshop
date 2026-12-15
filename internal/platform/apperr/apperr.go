// Package apperr defines the errors services raise on purpose. They travel
// over gRPC unchanged, so the gateway can tell a deliberate error that is safe to show
// to a client from an internal failure that is not.
package apperr

import (
	"context"
	"errors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const domain = "goshop"

// Error is a business error with a stable, machine-readable Reason.
type Error struct {
	Code    codes.Code
	Reason  string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Is matches errors by Reason, so errors.Is still works after a gRPC round trip.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Reason == e.Reason
}

// New returns an Error. Declare results as package variables and compare with errors.Is.
func New(code codes.Code, reason, message string) *Error {
	return &Error{Code: code, Reason: reason, Message: message}
}

// WithMessage returns a copy with a more specific message and the same Reason.
func (e *Error) WithMessage(message string) *Error {
	return &Error{Code: e.Code, Reason: e.Reason, Message: message}
}

// Invalid reports a request the caller has to fix.
func Invalid(message string) *Error {
	return New(codes.InvalidArgument, "INVALID_ARGUMENT", message)
}

// ToGRPC converts err for the wire. Unexpected errors lose their text, which
// may contain SQL or host names; the caller is responsible for logging them.
func ToGRPC(err error) error {
	if err == nil {
		return nil
	}
	if e, ok := errors.AsType[*Error](err); ok {
		st, detailErr := status.New(e.Code, e.Message).WithDetails(
			&errdetails.ErrorInfo{Reason: e.Reason, Domain: domain})
		if detailErr != nil {
			return status.Error(e.Code, e.Message)
		}
		return st.Err()
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "canceled")
	}
	// A failed call to another service keeps its code (for example Unavailable).
	if st, ok := status.FromError(err); ok {
		return status.Error(st.Code(), "upstream call failed")
	}
	return status.Error(codes.Internal, "internal error")
}

// FromGRPC turns a status produced by ToGRPC back into an *Error. Other errors are
// returned as they are.
func FromGRPC(err error) error {
	st, ok := status.FromError(err)
	if err == nil || !ok {
		return err
	}
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetDomain() == domain {
			return New(st.Code(), info.GetReason(), st.Message())
		}
	}
	return err
}
