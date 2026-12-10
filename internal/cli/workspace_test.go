package cli

import (
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestSaveBindingsRoundTripLeavesNoTempFiles(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	home := t.TempDir()
	workerInputEnvironment(&inputs, "HOME", home)

	want := &workspaceBindings{Bindings: []workspaceBinding{
		{Name: "alpha", Path: filepath.Join(home, "project")},
	}}
	if err := saveBindings(want, inputs.Paths); err != nil {
		t.Fatalf("saveBindings: %v", err)
	}

	got, err := loadBindings(inputs.Paths)
	if err != nil {
		t.Fatalf("loadBindings: %v", err)
	}
	if len(got.Bindings) != 1 || got.Bindings[0] != want.Bindings[0] {
		t.Fatalf("bindings = %+v, want %+v", got.Bindings, want.Bindings)
	}

	dir := filepath.Join(home, ".weft")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read bindings dir: %v", err)
	}
	for _, entry := range entries {
		if matched, _ := filepath.Match(".workspace-bindings-*.tmp", entry.Name()); matched {
			t.Fatalf("atomic temp file left behind: %s", entry.Name())
		}
	}
}

// TestSaveBindingsFileModeIsOwnerOnly asserts the bindings file is written
// 0o600. It is user-specific ~/.weft config, so other local users must not be
// able to read it.
func TestSaveBindingsFileModeIsOwnerOnly(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	home := t.TempDir()
	workerInputEnvironment(&inputs, "HOME", home)

	bindings := &workspaceBindings{Bindings: []workspaceBinding{
		{Name: "alpha", Path: filepath.Join(home, "project")},
	}}
	if err := saveBindings(bindings, inputs.Paths); err != nil {
		t.Fatalf("saveBindings: %v", err)
	}

	path, err := bindingsFilePath(inputs.Paths)
	if err != nil {
		t.Fatalf("bindingsFilePath: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat bindings file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("bindings file mode = %04o, want 0600", got)
	}
}
