package processtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestTaskRequiredInputsProcess(t *testing.T) {
	cliartifact.ParallelProcess(t)
	root, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "project-root"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		action, flag string
		other        []string
	}{
		{"claim", "--agent-id", []string{"--task-id=fixture"}},
		{"complete", "--summary", []string{"--task-id=fixture", "--agent-id=reporter"}},
		{"log_progress", "--percentage", []string{"--task-id=fixture", "--agent-id=reporter"}},
	} {
		t.Run(tt.action, func(t *testing.T) {
			code, help := runStoreCommand(t, root, home, "tasks", tt.action, "--help")
			marked := false
			for line := range strings.SplitSeq(help, "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), tt.flag+" ") && strings.Contains(line, "(required") {
					marked = true
				}
			}
			if code != 0 || !marked {
				t.Errorf("help exit=%d required marker for %s=%t", code, tt.flag, marked)
			}
			code, refusal := runStoreCommand(t, root, home, append([]string{"tasks", tt.action}, tt.other...)...)
			if code != 1 || !strings.Contains(refusal, "INVALID_PARAMS") || !strings.Contains(refusal, tt.flag) || strings.Contains(refusal, "plugin build-version check") {
				t.Errorf("omission exit=%d, want local INVALID_PARAMS naming %s", code, tt.flag)
			}
		})
	}
}
