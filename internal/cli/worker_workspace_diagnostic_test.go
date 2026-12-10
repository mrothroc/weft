package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/redaction"
)

func TestWorkerSourceStderrSharedBeforeError(t *testing.T) {
	const secret = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	const k = redaction.MinEnvValueLen
	middle, suffix := secret[k:2*k], secret[len(secret)-k:]
	t.Setenv("WEFT_API_TOKEN", secret)
	dir := t.TempDir()
	root := t.TempDir()
	executortest.WriteFakeEngine(t, filepath.Join(dir, "git"), "#!/bin/sh\nprintf started > \"$2/launched\"\nprintf 'before "+middle+" "+suffix+" after\\n' >&2\nexit 7\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := resolveWorkerSource(root)
	if _, e := os.Stat(filepath.Join(root, "launched")); e != nil {
		t.Fatal("source probe did not launch", e)
	}
	if err == nil || strings.Contains(err.Error(), middle) || strings.Contains(err.Error(), suffix) ||
		!strings.Contains(err.Error(), "before "+redaction.Marker+" "+redaction.Marker+" after") {
		t.Fatalf("source stderr reached decorated error: %v", err)
	}
}
