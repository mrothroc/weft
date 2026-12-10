package authconfig

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"wefthq.dev/weft/internal/config"
)

func TestBuildDiagnosticsReportsTokenPathPermissionsWithoutTokenContents(t *testing.T) {
	tmp := t.TempDir()
	tokenPath := filepath.Join(tmp, "session.json")
	if err := os.WriteFile(tokenPath, []byte(`{"id_token":"secret-token"}`), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	t.Setenv("WEFT_AUTH_TOKEN_PATH", tokenPath)

	diag := BuildDiagnostics(tmp, &config.ResolvedConfig{
		Scope:      config.ScopeProject,
		ConfigPath: filepath.Join(tmp, ".weft", "config.json"),
	})

	if diag.ResolvedAuthTokenPath != tokenPath {
		t.Fatalf("ResolvedAuthTokenPath = %q, want %q", diag.ResolvedAuthTokenPath, tokenPath)
	}
	if diag.AuthTokenPathState == nil || !diag.AuthTokenPathState.Exists || !diag.AuthTokenPathState.Readable {
		t.Fatalf("AuthTokenPathState = %+v, want existing readable path", diag.AuthTokenPathState)
	}
	if diag.ConfiguredTokenSources["environment"] != tokenPath {
		t.Fatalf("environment token source = %q, want %q", diag.ConfiguredTokenSources["environment"], tokenPath)
	}
	for _, repair := range diag.SuggestedRepairs {
		if repair == "secret-token" {
			t.Fatal("diagnostics leaked token content in repair text")
		}
	}
}

func TestInspectPathReportsAccessCheckMethod(t *testing.T) {
	tmp := t.TempDir()
	tokenPath := filepath.Join(tmp, "session.json")
	if err := os.WriteFile(tokenPath, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}

	state := inspectPath(tokenPath)

	if !state.Exists {
		t.Fatalf("inspectPath(%q).Exists = false, want true", tokenPath)
	}
	if state.AccessCheck == "" {
		t.Fatalf("inspectPath(%q).AccessCheck is empty, want %q", tokenPath, accessCheckMethod)
	}
	if state.AccessCheck != accessCheckMethod {
		t.Fatalf("inspectPath(%q).AccessCheck = %q, want %q", tokenPath, state.AccessCheck, accessCheckMethod)
	}
	if !validAccessCheckMethod(state.AccessCheck) {
		t.Fatalf("inspectPath(%q).AccessCheck = %q, want a documented method", tokenPath, state.AccessCheck)
	}
}

func TestAccessCheckMethodMatchesPlatform(t *testing.T) {
	want := "syscall"
	if runtime.GOOS == "windows" {
		want = "existence-only"
	}

	if accessCheckMethod != want {
		t.Fatalf("accessCheckMethod = %q, want %q for GOOS=%s", accessCheckMethod, want, runtime.GOOS)
	}
	if !validAccessCheckMethod(accessCheckMethod) {
		t.Fatalf("accessCheckMethod = %q, want a documented method", accessCheckMethod)
	}
}

func validAccessCheckMethod(method string) bool {
	switch method {
	case "syscall", "existence-only":
		return true
	default:
		return false
	}
}
