//go:build unix

package cliartifact

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testBR25Ordering(t *testing.T) {
	if err := bR25EngineBounds(180 * time.Second); err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"r25_necessity", "r25_poison"} {
		t.Run(scenario, func(t *testing.T) {
			poison := bNewAdmission(t, "main")
			poison = bCompile(t, poison, "./tools/cli-test-build-context", []string{"build", "-p", "1"}, map[string][]byte{"tools/cli-test-build-context/main.go": bGuardianSource(poison.Pool, ""), "tools/cli-test-build-context/p2_fixture_entry_guard.go": poison.Guard})
			raw, err := bReadFixture(poison.Binary)
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			if err = root.WriteFile("go", raw, 0700); err != nil {
				t.Fatal(err)
			}
			poison.Binary = filepath.Join(dir, "go")
			c, err := loadBuildContext()
			if err != nil {
				t.Fatal(err)
			}
			out, err := bR25OwnerRun(t, scenario, poison, c)
			t.Log(out.Output)
			if err = bR25AcceptOutcome(scenario, out, err); err != nil {
				t.Fatal(err)
			}
		})
	}
}
