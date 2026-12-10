package verification

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVerificationEvidenceRequiresCompletedTests(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOPROXY", "off")
	for _, tc := range []struct {
		name        string
		testBody    string
		wantFinding string
		wantSuccess bool
	}{
		{
			name:        "test_step_times_out",
			testBody:    `time.Sleep(6 * time.Second)`,
			wantFinding: "command timed out",
		},
		{
			name:        "test_step_fails_with_environment_signature",
			testBody:    `t.Fatal("dial tcp: connection refused")`,
			wantFinding: "due to environment constraints",
		},
		{
			name:        "build_and_tests_pass",
			testBody:    `t.Log("test completed")`,
			wantSuccess: true,
		},
		{
			name:        "no_changed_go_packages",
			testBody:    `t.Fatal("the unchanged package should not be tested")`,
			wantSuccess: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, base := selectionRepo(t)
			pkg := filepath.Join(root, "changed")
			started := filepath.Join(pkg, "test-started")
			timeout := tc.name == "test_step_times_out"
			testSource := "package changed\nimport (\"os\"; \"testing\")\n"
			if timeout {
				testSource += "import \"time\"\n"
			}
			testSource += `func TestEvidence(t *testing.T) {
	if err := os.WriteFile("test-started", nil, 0600); err != nil { t.Fatal(err) }
	` + tc.testBody + "\n}\n"
			writeFile(t, filepath.Join(pkg, "code_test.go"), testSource)
			testSelected := tc.name != "no_changed_go_packages"
			if !testSelected {
				base = selectionCommit(t, root)
				writeFile(t, filepath.Join(root, "README.md"), "Documentation-only change\n")
			}

			ctx := t.Context()
			if timeout {
				// Compile before starting the test deadline so a cold Go cache
				// does not consume the sleeping fixture's execution budget.
				cmd := exec.CommandContext(ctx, "go", "test", "-c", "-o", filepath.Join(t.TempDir(), "fixture.test"), "./changed")
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("compile timeout fixture: %v\n%s", err, out)
				}
				deadline, cancel := context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
				ctx = verificationTestDeadline{Context: deadline, started: started}
			}
			got, err := (&BuildTestGate{}).Evaluate(ctx, VerificationInput{Root: root, BaseCommit: base})
			if err != nil {
				t.Fatalf("Evaluate() error = %v", err)
			}
			_, markerErr := os.Stat(started)
			if (testSelected && markerErr != nil) || (!testSelected && !os.IsNotExist(markerErr)) {
				t.Fatalf("test startup marker error = %v, want test selected = %t", markerErr, testSelected)
			}
			if tc.wantFinding == "" {
				if len(got.Findings) != 0 {
					t.Fatalf("Evaluate() findings = %+v, want none", got.Findings)
				}
			} else if len(got.Findings) != 1 || got.Findings[0].Severity != "INFO" || got.Findings[0].Category != "environment" ||
				!strings.Contains(got.Findings[0].Message, "go test -v ./changed") || !strings.Contains(got.Findings[0].Message, tc.wantFinding) {
				t.Fatalf("Evaluate() findings = %+v, want one INFO environment finding containing %q", got.Findings, tc.wantFinding)
			}
			if got.CheckSucceeded != tc.wantSuccess {
				t.Errorf("Evaluate() CheckSucceeded = %t, want %t", got.CheckSucceeded, tc.wantSuccess)
			}
		})
	}
}

// verificationTestDeadline lets the command's derived context inherit a short
// deadline. After the fixture test starts, the outer evaluation sees a command
// timeout instead of treating that deadline as a canceled evaluation.
type verificationTestDeadline struct {
	context.Context
	started string
}

func (c verificationTestDeadline) Err() error {
	err := c.Context.Err()
	if err == context.DeadlineExceeded {
		if _, markerErr := os.Stat(c.started); markerErr == nil {
			return nil
		}
	}
	return err
}
