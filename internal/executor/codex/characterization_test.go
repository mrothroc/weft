package codex

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestCharacterization_TimeoutClassifiedAsFailedEvent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "slow-codex")
	content := `#!/bin/sh
sleep 30
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    300 * time.Millisecond,
	})

	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	events := collectEvents(t, ch)
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}

	failed, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event type = %T, want FailedEvent", events[0])
	}
	// DELIBERATE CHARACTERIZATION ANCHOR FLIP (R3 A2, per A1's finding):
	// the old hand-rolled run checked *exec.ExitError before
	// context.DeadlineExceeded, so the intended "timed out" branch was
	// near-dead code and a timeout surfaced as killed exit code -1. Now that
	// core/execproc classifies context state before ExitError, a timeout
	// properly classifies as execproc.Timeout and carries the originally
	// intended timed-out reason.
	if !strings.Contains(failed.Reason, "timed out") {
		t.Fatalf("reason = %q, want timed-out classification", failed.Reason)
	}
}

func TestCharacterization_WorkspacePrecedence(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	dir := t.TempDir()
	cwdFile := filepath.Join(dir, "cwd.txt")
	script := filepath.Join(dir, "pwd-codex")
	content := `#!/bin/sh
while [ "$#" -gt 0 ]; do
  case "$1" in
    -C)
      shift
      cd "$1" || exit 1
      ;;
  esac
  shift
done
cat > /dev/null
pwd > ` + cwdFile + `
`
	executortest.WriteFakeEngine(t, script, content)

	extraRoot := filepath.Join(dir, "extra-root")
	workspace := filepath.Join(dir, "workspace")
	workDir := filepath.Join(dir, "work-dir")
	for _, p := range []string{extraRoot, workspace, workDir} {
		if err := os.Mkdir(p, 0755); err != nil {
			t.Fatal(err)
		}
	}

	tests := []struct {
		name       string
		extraRoot  string
		workspace  string
		configRoot string
		want       string
	}{
		{
			name:       "extra_root_wins_over_workspace_and_config_workdir",
			extraRoot:  extraRoot,
			workspace:  workspace,
			configRoot: workDir,
			want:       extraRoot,
		},
		{
			name:       "workspace_wins_over_config_workdir",
			workspace:  workspace,
			configRoot: workDir,
			want:       workspace,
		},
		{
			name:       "config_workdir_used_when_only_workdir_set",
			configRoot: workDir,
			want:       workDir,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(cwdFile); err != nil && !os.IsNotExist(err) {
				t.Fatalf("remove cwd capture: %v", err)
			}

			exec := NewCodexExecutor(CodexConfig{
				BinaryPath: script,
				Timeout:    executortest.Timeout(),
				WorkDir:    tc.configRoot,
			})

			quest := testQuest()
			if tc.extraRoot != "" {
				quest.Context.Extra = map[string]any{"root": tc.extraRoot}
			}

			ch, err := exec.Execute(context.Background(), tc.workspace, quest)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			events := collectEvents(t, ch)
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if _, ok := events[0].(executor.CompleteEvent); !ok {
				t.Fatalf("event type = %T, want CompleteEvent", events[0])
			}

			gotBytes, err := os.ReadFile(cwdFile)
			if err != nil {
				t.Fatalf("reading cwd capture: %v", err)
			}
			got := strings.TrimSpace(string(gotBytes))
			gotResolved, _ := filepath.EvalSymlinks(got)
			wantResolved, _ := filepath.EvalSymlinks(tc.want)
			if gotResolved != wantResolved {
				t.Fatalf("cwd = %q, want %q", gotResolved, wantResolved)
			}
		})
	}
}

func TestCharacterization_WaitDelaySet(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "grandchild-pipe-codex")
	content := `#!/bin/sh
sleep 30 &
exit 0
`
	executortest.WriteFakeEngine(t, script, content)

	exec := NewCodexExecutor(CodexConfig{
		BinaryPath: script,
		Timeout:    executortest.Timeout(),
	})

	start := time.Now()
	ch, err := exec.Execute(context.Background(), "", testQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	events := collectEvents(t, ch)
	elapsed := time.Since(start)

	if elapsed > 15*time.Second {
		t.Fatalf("Execute should be bounded by WaitDelay when a grandchild holds stdout open; elapsed=%v", elapsed)
	}
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	failed, ok := events[0].(executor.FailedEvent)
	if !ok {
		t.Fatalf("event type = %T, want FailedEvent", events[0])
	}
	if !strings.Contains(failed.Reason, "WaitDelay") {
		t.Fatalf("reason = %q, want WaitDelay classification", failed.Reason)
	}
}

func TestLaunchRelativeWorkspaceNormalizedOnce(t *testing.T) {
	parent := t.TempDir()
	t.Chdir(parent)
	if err := os.Mkdir("workspace", 0700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(parent, "engine")
	executortest.WriteFakeEngine(t, script, "#!/bin/sh\nwhile [ \"$#\" -gt 0 ]; do\n if [ \"$1\" = -C ]; then shift; cd \"$1\" || exit 91; fi\n shift\ndone\nprintf '%s' \"$PWD\"\n")
	e := NewCodexExecutor(CodexConfig{BinaryPath: script, Timeout: executortest.Timeout()})
	events, err := e.Execute(t.Context(), "workspace", testQuest())
	if err != nil {
		t.Fatal(err)
	}
	complete := false
	for _, event := range collectEvents(t, events) {
		if _, ok := event.(executor.CompleteEvent); ok {
			complete = true
		}
	}
	if !complete {
		t.Fatal("relative native workspace applied twice or Git cwd differs")
	}
}
