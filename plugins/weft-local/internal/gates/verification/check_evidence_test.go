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
				!strings.Contains(got.Findings[0].Message, "go test -timeout=4m30s -count=1 -v ./changed") || !strings.Contains(got.Findings[0].Message, tc.wantFinding) {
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

func TestPrefixBindingAndFailures(t *testing.T) {
	for _, mode := range []string{"dirty", "mutate", "build", "test"} {
		t.Run(mode, func(t *testing.T) {
			input, bin := prefixFixture(t, "pkg/change.go")
			switch mode {
			case "dirty":
				writeFile(t, filepath.Join(input.Root, "go.mod"), "module changed\n")
			case "mutate":
				prefixLauncher(t, bin, "go1.2.3", "echo changed >> .weft/process.yaml")
			default:
				prefixLauncher(t, bin, "go1.2.3", "if [ \"$1\" = "+mode+" ]; then echo \"$GOCACHE\" >&2; exit 2; fi")
			}
			ev, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
			if ev.CheckSucceeded || len(ev.Evidence) != 0 || ev.EnvironmentSummary != "" {
				t.Fatalf("false pass %+v", ev)
			}
			if mode == "dirty" || mode == "mutate" {
				if err == nil || (mode == "dirty" && prefixCalls(t, bin) != "") {
					t.Fatalf("binding %v calls %q", err, prefixCalls(t, bin))
				}
				return
			}
			if err != nil || !ev.Blocked || len(ev.Findings) == 0 || !isCorrectnessFailure(ev.Findings[0]) || strings.Contains(ev.Findings[0].Message, "cache-sentinel") {
				t.Fatalf("failed %s: %+v %v", mode, ev, err)
			}
			if mode == "build" && strings.Contains(prefixCalls(t, bin), "test ") {
				t.Fatal("test after failed build")
			}
		})
	}
}

func TestPrefixLanding(t *testing.T) {
	input, bin := prefixFixture(t, "pkg/change.go")
	policy, err := LoadBoundPolicy(t.Context(), input.Root, input.ResultRef.HeadCommit)
	if err != nil {
		t.Fatal(err)
	}
	input.LandingPolicy = &policy
	input.ResultRef = nil
	input.LandingEnv = []string{"PATH=" + bin}
	gate := &BuildTestGate{}
	if _, err := gate.Evaluate(t.Context(), input); err == nil || !strings.Contains(err.Error(), "missing_env") || prefixCalls(t, bin) != "" {
		t.Fatalf("ambient input leaked: %v", err)
	}
	input.LandingEnv = append(input.LandingEnv, "GOCACHE=inside")
	prefixLauncher(t, bin, "go1.2.4", "exit 0")
	if _, err := gate.Evaluate(t.Context(), input); err == nil || !strings.Contains(err.Error(), "tool_version_mismatch") || prefixCalls(t, bin) != "version\n" {
		t.Fatalf("landing drift: %v", err)
	}
	prefixLauncher(t, bin, "go1.2.3", `test "$GOCACHE" = inside`)
	result, err := gate.Evaluate(t.Context(), input)
	if err != nil || !result.CheckSucceeded || len(result.Evidence) > 0 || prefixCalls(t, bin) != "version\nversion\nbuild ./...\ntest -count=1 -timeout=6.3s -v ./pkg\n" {
		t.Fatalf("landing %+v %v %q", result, err, prefixCalls(t, bin))
	}
}

func TestPrefixPassingBuildNeedsIdentity(t *testing.T) {
	input, bin := prefixFixture(t, "pkg/change.go")
	got, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || !got.CheckSucceeded {
		t.Fatalf("expected pass: %+v %v", got, err)
	}
	if len(got.Evidence) == 0 || !strings.Contains(got.EnvironmentSummary, "go1.2.3") {
		t.Fatalf("pass without identity: %+v calls %q", got, prefixCalls(t, bin))
	}
}

func TestPrefixWrapperTimeout(t *testing.T) {
	input, bin := prefixFixture(t, "pkg/change.go")
	config := strings.Replace(qualifiedPrefixPolicy, "go, test, -count=1", "./check, custom", 1)
	config = strings.Replace(config, "7s", "250ms", 1)
	writeFile(t, filepath.Join(input.Root, workflowPolicyPath), commandPolicyWorkflow+config)
	writeFile(t, filepath.Join(input.Root, "check"), `#!/bin/sh
test "$*" = "custom -timeout=225ms -count=1 -v ./pkg" && test "$GOCACHE" = cache-sentinel || exit 3
echo "$GOCACHE" >&2
exec /bin/sleep 10
`)
	runGit(t, input.Root, "commit", "-am", "wrapper")
	input.ResultRef.HeadCommit = selectionGit(t, input.Root, "rev-parse", "HEAD")
	result, err := (&BuildTestGate{}).Evaluate(t.Context(), input)
	if err != nil || result.CheckSucceeded || !result.Blocked || len(result.Evidence) > 0 || len(result.Findings) != 1 || result.Findings[0].ActionClass != "HUMAN_DECISION" || !strings.Contains(result.Findings[0].Message, "timed out") || strings.Contains(result.Findings[0].Message, "cache-sentinel") || prefixCalls(t, bin) != "version\nbuild ./...\n" {
		t.Fatalf("wrapper timeout: %+v %v", result, err)
	}
}
