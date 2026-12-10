package cli

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func checkInspectionRuntime(directory string) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	expected := map[string]bool{".": false, "maintenance": false, "maintenance/enrollment.lock": false, "maintenance/index.json": false}
	err = fs.WalkDir(root.FS(), ".", func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if _, ok := expected[path]; !ok {
			return fmt.Errorf("unexpected runtime artifact %q", path)
		}
		info, err := root.Lstat(path)
		if err != nil {
			return err
		}
		directory := path == "." || path == "maintenance"
		if info.IsDir() != directory || (!directory && !info.Mode().IsRegular()) {
			return fmt.Errorf("unexpected runtime artifact type %q", path)
		}
		expected[path] = true
		return nil
	})
	if err != nil {
		return err
	}
	for path, found := range expected {
		if !found {
			return fmt.Errorf("missing runtime artifact %q", path)
		}
	}
	data, err := root.ReadFile("maintenance/index.json")
	if err != nil {
		return err
	}
	var index struct{ Cohorts map[string]json.RawMessage }
	if err := json.Unmarshal(data, &index); err != nil {
		return err
	}
	if index.Cohorts == nil || len(index.Cohorts) != 0 {
		return fmt.Errorf("inspection left cohort records: %s", data)
	}
	return nil
}

func TestM0InspectionRuntimeInventoryControls(t *testing.T) {
	root := runtimeenv.SetRuntimeRoot(t)
	_, finish, err := maintenance.StartHost(t.Context(), t.TempDir(), "inspection")
	if err != nil {
		t.Fatal(err)
	}
	if err := checkInspectionRuntime(root); err == nil {
		t.Fatal("live cohort escaped inventory check")
	}
	if err := finish(); err != nil {
		t.Fatal(err)
	}
	if err := checkInspectionRuntime(root); err != nil {
		t.Fatal(err)
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	if err := directory.WriteFile("extra", []byte("unexpected"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkInspectionRuntime(root); err == nil {
		t.Fatal("extra runtime file escaped inventory check")
	}
}
