package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	coreplugin "wefthq.dev/weft/core/plugin"
)

func TestHTTPAuth_BearerToken(t *testing.T) {
	t.Setenv("WEFT_AUTH_TOKEN", "my-secret-token")

	auth := &AuthConfig{
		Type:     "bearer",
		TokenEnv: "WEFT_AUTH_TOKEN",
	}

	resolved, err := resolveAuth(auth, true)
	if err != nil {
		t.Fatalf("resolveAuth: %v", err)
	}

	req, _ := http.NewRequest("GET", "http://example.com", nil)
	resolved.apply(req)

	got := req.Header.Get("Authorization")
	if got != "Bearer my-secret-token" {
		t.Errorf("Authorization = %q, want %q", got, "Bearer my-secret-token")
	}
}

func TestHTTPAuth_CustomHeaders(t *testing.T) {
	t.Setenv("BFF_TOKEN", "bff-token-value")

	auth := &AuthConfig{
		Type: "custom",
		Headers: map[string]string{
			"X-BFF-Token": "${BFF_TOKEN}",
		},
	}

	resolved, err := resolveAuth(auth, true)
	if err != nil {
		t.Fatalf("resolveAuth: %v", err)
	}

	req, _ := http.NewRequest("GET", "http://example.com", nil)
	resolved.apply(req)

	got := req.Header.Get("X-BFF-Token")
	if got != "bff-token-value" {
		t.Errorf("X-BFF-Token = %q, want %q", got, "bff-token-value")
	}
}

func TestHTTPAuth_MissingEnvVar(t *testing.T) {
	auth := &AuthConfig{
		Type:     "bearer",
		TokenEnv: "NONEXISTENT_TOKEN_VAR_12345",
	}

	_, err := resolveAuth(auth, true)
	if err == nil {
		t.Fatal("expected error for missing env var")
	}
	if !strings.Contains(err.Error(), "NONEXISTENT_TOKEN_VAR_12345") {
		t.Errorf("error should mention missing var, got: %v", err)
	}
}

func TestHTTPAuth_NoAuth(t *testing.T) {
	resolved, err := resolveAuth(nil, false)
	if err != nil {
		t.Fatalf("resolveAuth: %v", err)
	}
	if resolved != nil {
		t.Error("expected nil for no auth config")
	}

	// Apply nil should be safe.
	req, _ := http.NewRequest("GET", "http://example.com", nil)
	var ra *resolvedAuth
	ra.apply(req) // should not panic
}

func TestHTTPAuth_NilApply(t *testing.T) {
	req, _ := http.NewRequest("GET", "http://example.com", nil)
	var ra *resolvedAuth
	ra.apply(req) // should not panic

	if len(req.Header) != 0 {
		t.Errorf("expected no headers, got %d", len(req.Header))
	}
}

func TestHTTPAuth_EveryRequest(t *testing.T) {
	t.Setenv("TEST_TOKEN", "persistent-token")

	auth := &AuthConfig{
		Type:     "bearer",
		TokenEnv: "TEST_TOKEN",
	}

	resolved, err := resolveAuth(auth, true)
	if err != nil {
		t.Fatalf("resolveAuth: %v", err)
	}

	// Apply to multiple requests.
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequest("GET", "http://example.com", nil)
		resolved.apply(req)
		got := req.Header.Get("Authorization")
		if got != "Bearer persistent-token" {
			t.Errorf("request %d: Authorization = %q", i, got)
		}
	}
}

// This guards a pre-existing defect: host-side HTTP token_env substitution
// bypassed the subprocess consumes_credentials declaration gate.
func TestHTTPAuthCredentialDeclarationGate(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, key := range coreplugin.CredentialEnvKeys() {
		for _, present := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s-%v", key, present), func(t *testing.T) {
				t.Setenv(key, "synthetic-operator-canary")
				if !present {
					if err := os.Unsetenv(key); err != nil {
						t.Fatal(err)
					}
				}
				manager := NewPluginManager()
				defer func() { _ = manager.Close() }()
				manifest := &Manifest{Name: "http-gating-fixture", Version: "1.0.0", Transport: "http", Endpoint: "https://fixture.invalid", Auth: &AuthConfig{Type: "bearer", TokenEnv: key}, Components: NewComponentMap(map[string]*Component{"storage": {Enabled: true}})}
				if err := manager.Load([]DiscoveredPlugin{{Manifest: manifest}}); err != nil {
					t.Fatal(err)
				}
				managed, ok := manager.GetPlugin(manifest.Name)
				if !ok {
					t.Fatal("fixture not loaded")
				}
				var pe *ProtocolError
				if managed.State != StateFailed || managed.Transport != nil || !errors.As(managed.Error, &pe) || pe.Code != "FORBIDDEN" || pe.ErrorKind() != "credential_environment_not_declared" {
					t.Fatalf("missing typed declaration refusal: state=%s error=%v", managed.State, managed.Error)
				}
				if strings.Contains(managed.Error.Error(), "synthetic-operator-canary") {
					t.Fatal("credential leaked in refusal")
				}
			})
		}
	}
	t.Run("declared-consumer", func(t *testing.T) {
		var requests atomic.Int32
		var authenticated atomic.Bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			authenticated.Store(r.Header.Get("Authorization") == "Bearer synthetic-operator-canary")
			w.WriteHeader(http.StatusNoContent)
		}))
		defer server.Close()
		// A declared consumer retains the pre-existing operator-token behavior.
		t.Setenv("WEFT_API_TOKEN", "synthetic-operator-canary")
		manager := NewPluginManager()
		defer func() { _ = manager.Close() }()
		manifest := &Manifest{Name: "http-consumer-fixture", Version: "1.0.0", Transport: "http", Endpoint: server.URL, ConsumesCredentials: true, Auth: &AuthConfig{Type: "bearer", TokenEnv: "WEFT_API_TOKEN"}}
		if err := manager.Load([]DiscoveredPlugin{{Manifest: manifest}}); err != nil {
			t.Fatal(err)
		}
		managed, _ := manager.GetPlugin(manifest.Name)
		if managed.State == StateFailed {
			t.Fatal(managed.Error)
		}
		if _, err := managed.Transport.Send(context.Background(), &Request{Component: "probe", Method: "get"}); err != nil {
			t.Fatal(err)
		}
		if requests.Load() != 1 || !authenticated.Load() {
			t.Fatal("declared consumer did not reach HTTP fixture")
		}
	})
}
