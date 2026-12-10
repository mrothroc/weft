package bffauth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
)

func TestSetBFFAuthHeaders(t *testing.T) {
	const jwt = "eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ1MSJ9.c2ln"
	tokenErr := errors.New("token backend down")
	tenantErr := errors.New("tenant lookup failed")

	tests := []struct {
		name     string
		tokenFn  mcp.TokenFunc
		tenantFn mcp.TenantFunc

		wantErrIs       error  // sentinel match, if any
		wantErrContains string // substring match on the error, if any
		wantAuth        string // expected Authorization value ("" = must be absent)
		wantBFF         string
		wantTenant      string
	}{
		{
			name:       "JWT token sets Authorization and X-BFF-Token",
			tokenFn:    func(ctx context.Context) (string, error) { return jwt, nil },
			tenantFn:   func(ctx context.Context) (string, error) { return "tenant-1", nil },
			wantAuth:   "Bearer " + jwt,
			wantBFF:    jwt,
			wantTenant: "tenant-1",
		},
		{
			name:       "opaque token omits Authorization (daemon_metrics regression)",
			tokenFn:    func(ctx context.Context) (string, error) { return "opaque-session-token", nil },
			tenantFn:   func(ctx context.Context) (string, error) { return "tenant-1", nil },
			wantAuth:   "",
			wantBFF:    "opaque-session-token",
			wantTenant: "tenant-1",
		},
		{
			name:       "one-dot token is not JWT-shaped",
			tokenFn:    func(ctx context.Context) (string, error) { return "left.right", nil },
			tenantFn:   func(ctx context.Context) (string, error) { return "tenant-1", nil },
			wantAuth:   "",
			wantBFF:    "left.right",
			wantTenant: "tenant-1",
		},
		{
			name:       "three-dot token is not JWT-shaped",
			tokenFn:    func(ctx context.Context) (string, error) { return "a.b.c.d", nil },
			tenantFn:   func(ctx context.Context) (string, error) { return "tenant-1", nil },
			wantAuth:   "",
			wantBFF:    "a.b.c.d",
			wantTenant: "tenant-1",
		},
		{
			name:            "blank token rejected",
			tokenFn:         func(ctx context.Context) (string, error) { return "", nil },
			tenantFn:        func(ctx context.Context) (string, error) { return "tenant-1", nil },
			wantErrIs:       ErrEmptyBFFToken,
			wantErrContains: "empty token",
		},
		{
			name:            "whitespace-only token rejected",
			tokenFn:         func(ctx context.Context) (string, error) { return "  \t\n", nil },
			tenantFn:        func(ctx context.Context) (string, error) { return "tenant-1", nil },
			wantErrIs:       ErrEmptyBFFToken,
			wantErrContains: "empty token",
		},
		{
			name:            "token error wrapped with auth token prefix",
			tokenFn:         func(ctx context.Context) (string, error) { return "", tokenErr },
			tenantFn:        func(ctx context.Context) (string, error) { return "tenant-1", nil },
			wantErrIs:       tokenErr,
			wantErrContains: "auth token: token backend down",
		},
		{
			name:            "tenant error wrapped with tenant ID prefix",
			tokenFn:         func(ctx context.Context) (string, error) { return jwt, nil },
			tenantFn:        func(ctx context.Context) (string, error) { return "", tenantErr },
			wantErrIs:       tenantErr,
			wantErrContains: "tenant ID: tenant lookup failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, "http://bff.example/api", nil)
			if err != nil {
				t.Fatalf("new request: %v", err)
			}

			err = SetBFFAuthHeaders(context.Background(), req, tt.tokenFn, tt.tenantFn)

			if tt.wantErrIs != nil || tt.wantErrContains != "" {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				if tt.wantErrIs != nil && !errors.Is(err, tt.wantErrIs) {
					t.Errorf("errors.Is(%v, %v) = false", err, tt.wantErrIs)
				}
				if tt.wantErrContains != "" && !strings.Contains(err.Error(), tt.wantErrContains) {
					t.Errorf("error = %q, want substring %q", err.Error(), tt.wantErrContains)
				}
				return
			}
			if err != nil {
				t.Fatalf("SetBFFAuthHeaders: %v", err)
			}

			if got, ok := req.Header["Authorization"]; tt.wantAuth == "" {
				if ok {
					t.Errorf("Authorization header present (%q), want absent", got)
				}
			} else if req.Header.Get("Authorization") != tt.wantAuth {
				t.Errorf("Authorization = %q, want %q", req.Header.Get("Authorization"), tt.wantAuth)
			}
			if got := req.Header.Get("X-BFF-Token"); got != tt.wantBFF {
				t.Errorf("X-BFF-Token = %q, want %q", got, tt.wantBFF)
			}
			if got := req.Header.Get("X-Tenant-ID"); got != tt.wantTenant {
				t.Errorf("X-Tenant-ID = %q, want %q", got, tt.wantTenant)
			}
		})
	}
}

// TestSetBFFAuthHeaders_TokenErrorSetsNoHeaders pins fail-fast behavior:
// when the token cannot be resolved (error or blank), no auth header may
// leak onto the request.
func TestSetBFFAuthHeaders_TokenErrorSetsNoHeaders(t *testing.T) {
	for _, tokenFn := range []mcp.TokenFunc{
		func(ctx context.Context) (string, error) { return "", errors.New("boom") },
		func(ctx context.Context) (string, error) { return "", nil },
	} {
		req, err := http.NewRequest(http.MethodGet, "http://bff.example/api", nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		if err := SetBFFAuthHeaders(context.Background(), req, tokenFn,
			func(ctx context.Context) (string, error) { return "tenant-1", nil }); err == nil {
			t.Fatal("expected error")
		}
		if len(req.Header) != 0 {
			t.Errorf("headers leaked on failure: %v", req.Header)
		}
	}
}
