//go:build darwin || linux

package singleshot

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// These unit seams stay under the existing isolation test so the capstone's
// six top-level scenario identities remain unchanged.
func testSingleShotWitnessHelpers(t *testing.T) {
	t.Run("recorder_semantics", testAssertionRecorder)
	t.Run("containment_review", testSingleShotContainmentReview)
	t.Run("paths_with_spaces", func(t *testing.T) {
		f := &singleShotFixture{evidence: t.TempDir(), home: filepath.Join(t.TempDir(), "home with spaces")}
		want := []string{filepath.Join(t.TempDir(), "a path with spaces"), filepath.Join(t.TempDir(), "another path\twith tabs")}
		singleShotWrite(t, filepath.Join(f.evidence, "roots"), strings.Join(want, "\n")+"\n", 0600)
		singleShotWrite(t, filepath.Join(f.evidence, "modes"), "mode with spaces\n", 0600)
		singleShotWrite(t, filepath.Join(f.evidence, "home"), f.home+"\n", 0600)
		if got := f.engineRoots(t); !reflect.DeepEqual(got, want) {
			t.Errorf("roots=%q want %q", got, want)
		}
		if got := f.engineModes(t); !reflect.DeepEqual(got, []string{"mode with spaces"}) {
			t.Errorf("modes=%q", got)
		}
		f.assertEngineHome(t)
	})
	t.Run("canonical_workspace_alias", func(t *testing.T) {
		runtime := t.TempDir()
		root := t.TempDir()
		workspace := filepath.Join(runtime, "workspaces", "lease with spaces")
		if err := os.MkdirAll(workspace, 0700); err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(t.TempDir(), "runtime alias")
		if err := os.Symlink(runtime, alias); err != nil {
			t.Fatal(err)
		}
		(&singleShotFixture{runtime: runtime, root: root}).assertProvisionedWorkspace(t, []string{filepath.Join(alias, "workspaces", "lease with spaces")})
		// Successful runs remove their workspace before the capstone reads witnesses.
		if err := os.RemoveAll(workspace); err != nil {
			t.Fatal(err)
		}
		(&singleShotFixture{runtime: runtime, root: root}).assertProvisionedWorkspace(t, []string{filepath.Join(alias, "workspaces", "lease with spaces")})
	})
	// The invoking operator's home is unreachable here: TestRunnerIsolatesTestProcessHome
	// guards RunTests' runtimeenv isolation.
	for _, tc := range []struct{ name, diagnostic string }{
		{"relative", "no absolute workspace/repository path"},
		{"operator_alias", "engine executed in the operator checkout"},
		{"duplicate_gate", "expected exactly one"},
		{"later_attempt", "evaluation attempt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expectAssertionRejected(t, tc.diagnostic, func(reporter *recordedAssertions) {
				runWitnessProbe(t, reporter, tc.name)
			})
		})
	}
}

func runWitnessProbe(t *testing.T, reporter assertionReporter, probe string) {
	t.Helper()
	switch probe {
	case "relative":
		(&singleShotFixture{}).assertRunPathsUnderTestTree(reporter, `workspace="relative/path"`)
	case "operator_alias":
		runtime := t.TempDir()
		realRoot := filepath.Join(runtime, "workspaces", "operator")
		if err := os.MkdirAll(realRoot, 0700); err != nil {
			t.Fatal(err)
		}
		canonical, err := filepath.EvalSymlinks(realRoot)
		if err != nil {
			t.Fatal(err)
		}
		alias := filepath.Join(t.TempDir(), "source alias")
		if err := os.Symlink(realRoot, alias); err != nil {
			t.Fatal(err)
		}
		(&singleShotFixture{runtime: runtime, root: alias}).assertProvisionedWorkspace(reporter, []string{canonical})
	case "duplicate_gate", "later_attempt":
		line := `gate="acceptance_check" edge="working->gate_check" evaluation_attempt=1 outcome=passed audit=confirmed` + "\n"
		if probe == "duplicate_gate" {
			line += line
		} else {
			line = strings.Replace(line, "evaluation_attempt=1", "evaluation_attempt=2", 1)
		}
		assertGateEvaluated(reporter, line, "acceptance_check", "working->gate_check")
	default:
		t.Fatalf("unknown witness probe %q", probe)
	}
}
