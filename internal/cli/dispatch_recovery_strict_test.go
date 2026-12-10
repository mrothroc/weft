package cli

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRecoveryCaseVariantOverride(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "evidence.json")
	if err := os.WriteFile(file, []byte(`{"recovery_id":"x","Recovery_ID":"x"}`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := newDispatchRecoveryCommand()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"complete", "--root", root, "--actor", "a", "--run-id", "r", "--admission-key", "k", "--recovery-id", "x", "--evidence-file", file})
	if err := cmd.ExecuteContext(t.Context()); err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}
