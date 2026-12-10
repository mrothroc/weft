package weftlocal

import (
	"context"
	"errors"
	"net"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestClassifyStoreError(t *testing.T) {
	base := errors.New("store failed")
	opErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
	dnsErr := &net.DNSError{Err: "no such host", Name: "example.invalid"}

	tests := []struct {
		name string
		err  error
		want error
	}{
		{name: "nil", err: nil, want: nil},
		{name: "deadline", err: context.DeadlineExceeded, want: ErrProviderTimeout},
		{name: "conflict", err: model.ErrConflict, want: daemon.ErrLeaseConflict},
		{name: "net op", err: opErr, want: ErrProviderUnavailable},
		{name: "dns", err: dnsErr, want: ErrProviderUnavailable},
		{name: "default", err: base, want: ErrProviderInternal},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyStoreError(tt.err)
			if tt.want == nil {
				if got != nil {
					t.Fatalf("classifyStoreError(%v) = %v, want nil", tt.err, got)
				}
				return
			}
			if !errors.Is(got, tt.want) {
				t.Fatalf("classifyStoreError(%v) = %v, want category %v", tt.err, got, tt.want)
			}
			if !errors.Is(got, tt.err) {
				t.Fatalf("classifyStoreError(%v) should wrap original error, got %v", tt.err, got)
			}
		})
	}
}
