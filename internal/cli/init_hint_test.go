package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestWeftInit_DefaultOutputIsCLIOnly pins that init's default output names
// only what init did, points once at the executor guide, and ends with the
// next CLI command; the host-executor explanation, install detail and
// detection JSON belong behind that guide, not in init's default output.
func TestWeftInit_DefaultOutputIsCLIOnly(t *testing.T) {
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
				"Wrote .weft/.gitignore",
				"weft docs get --topic multi-executor",
				"weft projects create --name <name>",
			} {
				if !strings.Contains(output, want) {
					t.Errorf("init output missing %q:\n%s", want, output)
				}
			}
			for _, absent := range []string{
				"claude is the default executor",
				"Executor detection results:",
				"weft install writes",
				".mcp.json",
				".claude/.weft-managed-index.json",
				"docs action=get",
			} {
				if strings.Contains(output, absent) {
					t.Errorf("init default output should omit %q:\n%s", absent, output)
				}
			}
			if !strings.HasSuffix(output, nextCLIAction) {
				t.Errorf("init default output must end with the next CLI command %q:\n%s", nextCLIAction, output)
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
