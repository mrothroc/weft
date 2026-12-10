package plugin

import (
	"os"
	"strings"
	"testing"
)

func TestSubstituteEnv_Simple(t *testing.T) {
	t.Setenv("WEFT_API_URL", "https://api.example.com")
	got, err := SubstituteEnv("${WEFT_API_URL}")
	if err != nil {
		t.Fatalf("SubstituteEnv: %v", err)
	}
	if got != "https://api.example.com" {
		t.Errorf("got %q, want %q", got, "https://api.example.com")
	}
}

func TestSubstituteEnv_UnsetVar(t *testing.T) {
	os.Unsetenv("UNSET_VAR_12345")
	_, err := SubstituteEnv("${UNSET_VAR_12345}")
	if err == nil {
		t.Fatal("expected error for unset variable")
	}
	if !strings.Contains(err.Error(), "UNSET_VAR_12345") {
		t.Errorf("error should mention variable name, got: %v", err)
	}
}

func TestSubstituteEnv_NoVarSyntax(t *testing.T) {
	got, err := SubstituteEnv("https://api.example.com")
	if err != nil {
		t.Fatalf("SubstituteEnv: %v", err)
	}
	if got != "https://api.example.com" {
		t.Errorf("got %q, want %q", got, "https://api.example.com")
	}
}

func TestSubstituteEnv_Multiple(t *testing.T) {
	t.Setenv("HOST", "localhost")
	t.Setenv("PORT", "8080")
	got, err := SubstituteEnv("${HOST}:${PORT}")
	if err != nil {
		t.Fatalf("SubstituteEnv: %v", err)
	}
	if got != "localhost:8080" {
		t.Errorf("got %q, want %q", got, "localhost:8080")
	}
}

func TestSubstituteEnv_BinaryFieldNotSubstituted(t *testing.T) {
	// This test documents that binary fields should NOT be passed through SubstituteEnv.
	// The caller (ParseManifest) is responsible for only substituting endpoint.
	t.Setenv("INJECTED", "malicious")
	got, err := SubstituteEnv("${INJECTED}")
	if err != nil {
		t.Fatalf("SubstituteEnv: %v", err)
	}
	// SubstituteEnv itself substitutes — the security boundary is that callers
	// must NOT call SubstituteEnv on the binary field.
	if got != "malicious" {
		t.Errorf("got %q, want %q", got, "malicious")
	}
}
