package executor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCloneUsesHostDiagnosticSanitizer(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(t.TempDir(), "launched")
	script := "#!/bin/sh\nprintf started > \"$WEFT_DIAGNOSTIC_MARKER\"\nprintf 'raw-before CD FGH raw-after\\n' >&2\nexit 7\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("WEFT_DIAGNOSTIC_MARKER", marker)
	called := false
	ctx := WithDiagnosticSanitizer(t.Context(), func(original string) string {
		called = true
		if !strings.Contains(original, "CD FGH") {
			t.Fatal("host did not receive original bytes")
		}
		return "sanitized-fixture"
	})
	p, err := NewProvisioner(ModeGitClone)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Provision(ctx, ProvisionOpts{TaskID: "task", RepoURL: filepath.Join(t.TempDir(), "repo")})
	if _, e := os.Stat(marker); e != nil {
		t.Fatal("clone never started", e, "provision", err)
	}
	if !called || err == nil || !strings.Contains(err.Error(), "sanitized-fixture") || strings.Contains(err.Error(), "CD FGH") {
		t.Fatalf("clone bypassed host classification: %v", err)
	}
}
