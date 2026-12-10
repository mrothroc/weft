package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestWeftInit_ExplainsHostExecutorAndClaudeFiles pins two first-use answers
// in init's output: why claude is never listed by detection (it is the
// default executor and always enabled), and that the files weft install
// writes under .claude/ are machine-local and are not committed.
func TestWeftInit_ExplainsHostExecutorAndClaudeFiles(t *testing.T) {
	for name, found := range map[string]map[string]string{
		"no executors": nil,
		"codex found":  {"codex": "/usr/local/bin/codex", "claude": "/usr/local/bin/claude"},
	} {
		t.Run(name, func(t *testing.T) {
			cleanup := stubLookPath(t, found)
			defer cleanup()
			chdirForTest(t, t.TempDir())
			cmd := &cobra.Command{}
			buf := new(strings.Builder)
			cmd.SetOut(buf)
			if err := runInit(cmd, nil); err != nil {
				t.Fatalf("runInit failed: %v", err)
			}
			output := buf.String()
			for _, want := range []string{
				"claude is the default executor and is always enabled",
				"Executors are only needed to dispatch work to an engine (weft tasks dispatch); the first task needs none.",
				"weft docs get --topic multi-executor",
				"do not commit them",
				".claude/.weft-managed-index.json",
			} {
				if !strings.Contains(output, want) {
					t.Errorf("init output missing %q:\n%s", want, output)
				}
			}
			if strings.Contains(output, "docs action=get") {
				t.Errorf("init is a CLI command and must not print MCP syntax:\n%s", output)
			}
		})
	}
}

// nativeSessionModelHintFor is the operator-facing line every init surface
// prints for an executor whose adapter runs workflow stages in a native
// session. Its preset carries no model, so without one the first dispatch
// refuses with STAGE_MODEL_REQUIRED.
func nativeSessionModelHintFor(name string) string {
	return "Executor " + name + " runs workflow stages in a native session and needs a model: pass --model on the dispatch, set the stage's execution.model, or define it under executors: in .weft/daemon.yaml with model: <available-model-id>; otherwise dispatch refuses with STAGE_MODEL_REQUIRED. See weft docs get --topic multi-executor"
}

func TestInitExecutorSurfacesSayNativeSessionExecutorsNeedAModel(t *testing.T) {
	t.Run("add-executor", func(t *testing.T) {
		for name, wantHint := range map[string]bool{"pi": true, "codex": true, "opencode": false} {
			t.Run(name, func(t *testing.T) {
				cleanup := stubLookPath(t, map[string]string{name: "/usr/local/bin/" + name})
				defer cleanup()
				chdirForTest(t, t.TempDir())
				cmd := &cobra.Command{}
				buf := new(strings.Builder)
				cmd.SetOut(buf)
				if err := runAddExecutor(cmd, []string{name}); err != nil {
					t.Fatalf("runAddExecutor(%s): %v", name, err)
				}
				if got := strings.Contains(buf.String(), nativeSessionModelHintFor(name)); got != wantHint {
					t.Fatalf("add-executor %s model hint present=%v, want %v:\n%s", name, got, wantHint, buf.String())
				}
				if !wantHint && strings.Contains(buf.String(), "STAGE_MODEL_REQUIRED") {
					t.Fatalf("add-executor %s printed a model requirement it does not have:\n%s", name, buf.String())
				}
			})
		}
	})

	t.Run("detection report", func(t *testing.T) {
		buf := new(strings.Builder)
		detected := []DetectedExecutor{
			{Name: "pi", Adapter: "pi", Path: "/usr/local/bin/pi", Detected: true},
			{Name: "opencode", Adapter: "opencode", Path: "/usr/local/bin/opencode", Detected: true},
			{Name: "codex", Adapter: "codex"},
		}
		if err := reportDetectedExecutors(detected, buf); err != nil {
			t.Fatal(err)
		}
		var report executorDetectionReport
		out := buf.String()
		if err := json.Unmarshal([]byte(out[strings.Index(out, "{"):]), &report); err != nil {
			t.Fatalf("decode report: %v\n%s", err, out)
		}
		if !strings.Contains(report.Hint, nativeSessionModelHintFor("pi")) {
			t.Errorf("detection hint omits pi's model requirement: %s", report.Hint)
		}
		for _, absent := range []string{nativeSessionModelHintFor("opencode"), nativeSessionModelHintFor("codex")} {
			if strings.Contains(report.Hint, absent) {
				t.Errorf("detection hint names a model requirement for an executor that is not detected or does not need one: %s", report.Hint)
			}
		}
	})

	t.Run("interactive enable", func(t *testing.T) {
		weftDir := filepath.Join(t.TempDir(), ".weft")
		if err := os.Mkdir(weftDir, 0o755); err != nil {
			t.Fatal(err)
		}
		buf := new(strings.Builder)
		detected := []DetectedExecutor{{Name: "pi", Adapter: "pi", Path: "/usr/local/bin/pi", Detected: true}}
		if err := promptEnableExecutors(detected, strings.NewReader("y\n"), buf, weftDir); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(buf.String(), nativeSessionModelHintFor("pi")) {
			t.Fatalf("interactive enable omits pi's model requirement:\n%s", buf.String())
		}
	})
}
