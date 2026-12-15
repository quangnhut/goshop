package apperr_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/quangnhut/goshop/internal/platform/apperr"
)

func TestRoundTripKeepsReason(t *testing.T) {
	errStock := apperr.New(codes.FailedPrecondition, "INSUFFICIENT_STOCK", "not enough stock")
	got := apperr.FromGRPC(apperr.ToGRPC(fmt.Errorf("reserve: %w", errStock.WithMessage("only 2 left"))))
	if !errors.Is(got, errStock) {
		t.Fatalf("errors.Is failed after round trip: %v", got)
	}
	if got.Error() != "only 2 left" {
		t.Errorf("message = %q", got.Error())
	}
}

func TestToGRPCHidesInternals(t *testing.T) {
	tests := map[string]struct {
		err  error
		code codes.Code
	}{
		"unknown":  {errors.New("pq: password for db-1 is wrong"), codes.Internal},
		"deadline": {fmt.Errorf("query: %w", context.DeadlineExceeded), codes.DeadlineExceeded},
		"upstream": {status.Error(codes.Unavailable, "dial 10.0.0.1"), codes.Unavailable},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			st, _ := status.FromError(apperr.ToGRPC(tt.err))
			if st.Code() != tt.code {
				t.Errorf("code = %v, want %v", st.Code(), tt.code)
			}
			if st.Message() == tt.err.Error() {
				t.Errorf("internal message leaked: %q", st.Message())
			}
			if _, ok := errors.AsType[*apperr.Error](apperr.FromGRPC(st.Err())); ok {
				t.Error("internal failure must not become a public error")
			}
		})
	}
}
