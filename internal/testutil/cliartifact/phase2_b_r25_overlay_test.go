//go:build unix

package cliartifact

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func testBR25OverlayComposition(t *testing.T) {
	c := deltaControlContext(t)
	owned, err := os.OpenRoot(c.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owned.Close() }()
	if err = owned.MkdirAll("internal/cli/processtest", 0700); err != nil {
		t.Fatal(err)
	}
	replacements := map[string]string{}
	for _, base := range []string{"p2_b_owner_test.go", "p2_b_guard_test.go"} {
		if err = owned.WriteFile(base, []byte("package processtest\n"), 0600); err != nil {
			t.Fatal(err)
		}
		replacements[filepath.Join(c.Root, "internal/cli/processtest", base)] = filepath.Join(c.Root, base)
	}
	raw, _ := json.Marshal(struct{ Replace map[string]string }{replacements})
	deltaControlWrite(t, filepath.Join(c.Root, "parent.json"), raw)
	c.CompilerFlags = []string{"-p=1", "-overlay=" + filepath.Join(c.Root, "parent.json")}
	combined, err := contextOverlay(c, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	actual, err := readOverlay(combined, c.Cwd)
	if err != nil || len(actual) != 3 {
		t.Fatalf("owner overlay did not compose three disjoint keys: %v %v", actual, err)
	}
	delta := deltaControlOverlay(t, c, "internal/cli/a_fault_test.go", "package cli\n")
	for _, kind := range []DriverDelta{EnrollmentOverlay, EnrollmentWAL} {
		t.Run(string(kind), func(t *testing.T) {
			flags := []string{"-p=1", "-overlay=" + delta}
			if kind == EnrollmentWAL {
				flags = append(flags, "-modfile="+filepath.Join(c.Root, "go.mod"))
			}
			plan, err := prepareDriverInputs(c, kind, flags, nil)
			if err != nil {
				t.Fatal(err)
			}
			for key := range replacements {
				if plan.Inputs.Overlay[key] != bytesDigest([]byte("package processtest\n")) {
					t.Fatal("inherited overlay lost", key)
				}
			}
			t.Log("owner and child composition accepted", kind)
		})
	}
	replacements[filepath.Join(c.Root, "internal/testutil/cliartifact/build_context.go")] = filepath.Join(c.Root, "p2_b_guard_test.go")
	raw, _ = json.Marshal(struct{ Replace map[string]string }{replacements})
	deltaControlWrite(t, filepath.Join(c.Root, "parent.json"), raw)
	_, err = contextOverlay(c, t.TempDir())
	deltaControlRefusal(t, err, "provenance overlay collision")
}
