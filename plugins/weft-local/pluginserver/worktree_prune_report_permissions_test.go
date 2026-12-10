package pluginserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorktreePruneReportPermissionDiagnostic(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "report.json")
	previous := "previous report\n"
	if err := os.WriteFile(path, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	report := worktreePruneReport{Complete: true, Retained: []retainedWorktree{{RootPath: "retained-root"}}}
	err = writeWorktreePruneReport(path, report)
	if err == nil {
		t.Fatal("unsafe report directory accepted")
	}
	for _, want := range []string{dir, "0755", "chmod 0700 " + dir} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("permission refusal missing %q: %v", want, err)
		}
	}
	stat, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stat.Mode().Perm() != 0755 {
		t.Error("permission refusal changed directory mode")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != previous {
		t.Error("permission refusal replaced prior report")
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeWorktreePruneReport(path, report); err != nil {
		t.Fatalf("owner-only directory refused: %v", err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "retained-root") {
		t.Error("owner-only directory did not receive report")
	}
}
