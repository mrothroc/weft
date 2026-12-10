package servertest

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

type startupPruneLogs struct {
	mu   sync.Mutex
	rows []map[string]any
}

func (l *startupPruneLogs) Write(data []byte) (int, error) {
	var row map[string]any
	if err := json.Unmarshal(data, &row); err != nil {
		return 0, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rows = append(l.rows, row)
	return len(data), nil
}

func (l *startupPruneLogs) snapshot() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any(nil), l.rows...)
}

// A worker registered through the harness against a Git source root runs the
// startup worktree prune to completion inside the harness's own runtime root.
// A complete pass that retains nothing writes no report, so the clean summary
// (errors=0, complete) is the evidence; a refused layout logs errors=1.
func TestWorkerHarnessStartupPruneRuns(t *testing.T) {
	logs := &startupPruneLogs{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	source := filepath.Join(t.TempDir(), "source")
	gitfixture.Init(t, source, gitfixture.InitOptions{})
	h := NewWorkerHarness(t)
	identity := WorkerIdentity()
	identity.Labels = map[string]string{coreworker.ProjectRootLabel: source}
	MustResultBytes(t, h.Call(daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: identity}))

	var summary map[string]any
	for _, row := range logs.snapshot() {
		if row["msg"] == "worker startup worktree prune incomplete; deferred to next start" {
			t.Fatalf("startup prune refused: %v", row["error"])
		}
		if row["msg"] == "worker startup worktree prune complete" {
			summary = row
		}
	}
	if summary == nil {
		t.Fatal("startup prune summary was not logged")
	}
	if summary["errors"] != float64(0) || summary["incomplete"] != false {
		t.Fatalf("startup prune incomplete: %v", summary)
	}

	inputs := h.Plugin.RuntimeInputs()
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatalf("harness runtime inputs: %v", err)
	}
	if inputs.Home == os.Getenv("HOME") || inputs.RuntimeDir == os.Getenv(runtimepath.Env) {
		t.Fatalf("harness runtime inputs inherited the ambient HOME or runtime root: %+v", inputs)
	}
	for _, path := range []string{inputs.Home, inputs.TempDir, layout.Root} {
		if !strings.HasPrefix(path, os.TempDir()) && !strings.HasPrefix(path, mustEvalSymlinks(t, os.TempDir())) {
			t.Fatalf("harness runtime path %q is outside the test temp directory", path)
		}
	}
}

func mustEvalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}
