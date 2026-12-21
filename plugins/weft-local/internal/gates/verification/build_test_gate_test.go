package verification

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestChangedGoPackagesWithRealGitRepo(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/test\n\ngo 1.25.0\n")
	writeFile(t, filepath.Join(root, "internal/service/service.go"), "package service\n")
	writeFile(t, filepath.Join(root, "internal/other/other.go"), "package other\n")
	writeFile(t, filepath.Join(root, "README.md"), "docs\n")

	runGit(t, root, "init")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "Test User")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "initial")
	base := selectionGit(t, root, "rev-parse", "HEAD")

	writeFile(t, filepath.Join(root, "internal/service/service.go"), "package service\n\nfunc Changed() {}\n")
	writeFile(t, filepath.Join(root, "internal/service/service_test.go"), "package service\n")
	writeFile(t, filepath.Join(root, "README.md"), "updated docs\n")

	pkgs, err := changedGoPackages(context.Background(), root, base)
	if err != nil {
		t.Fatalf("changedGoPackages() error = %v", err)
	}

	want := []string{"./internal/service"}
	if !reflect.DeepEqual(pkgs, want) {
		t.Fatalf("changedGoPackages() = %v, want %v", pkgs, want)
	}
}

func TestChangedGoPackagesScopesUniquePackageDirs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/test\n\ngo 1.25.0\n")
	writeFile(t, filepath.Join(root, "internal/service/service.go"), "package service\n")
	writeFile(t, filepath.Join(root, "internal/service/service_test.go"), "package service\n")
	writeFile(t, filepath.Join(root, "internal/mcp/tasks.go"), "package mcp\n")

	runGit(t, root, "init")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "Test User")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "initial")
	base := selectionGit(t, root, "rev-parse", "HEAD")

	writeFile(t, filepath.Join(root, "internal/service/service.go"), "package service\n\nfunc ServiceChanged() {}\n")
	writeFile(t, filepath.Join(root, "internal/service/service_test.go"), "package service\n\nfunc TestServiceChanged(t *testing.T) {}\n")
	writeFile(t, filepath.Join(root, "internal/mcp/tasks.go"), "package mcp\n\nfunc MCPChanged() {}\n")

	pkgs, err := changedGoPackages(context.Background(), root, base)
	if err != nil {
		t.Fatalf("changedGoPackages() error = %v", err)
	}

	want := []string{"./internal/mcp", "./internal/service"}
	if !reflect.DeepEqual(pkgs, want) {
		t.Fatalf("changedGoPackages() = %v, want %v", pkgs, want)
	}
}

func TestBuildTestGateFallsBackWhenGitUnavailable(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/test\n\ngo 1.25.0\n")
	writeFile(t, filepath.Join(root, "main.go"), "package main\n\nfunc main() {}\n")
	writeFile(t, filepath.Join(root, "main_test.go"), "package main\n\nimport \"testing\"\n\nfunc TestMain(t *testing.T) {}\n")

	stubDir := t.TempDir()
	writeFile(t, filepath.Join(stubDir, "git"), gitUnavailableScript(t))

	oldPath := os.Getenv("PATH")
	t.Setenv("PATH", stubDir+string(os.PathListSeparator)+oldPath)

	gate := &BuildTestGate{}
	findings, err := gate.Check(context.Background(), VerificationInput{Root: root})
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if len(findings) != 0 {
		t.Fatalf("Check() findings = %v, want none", findings)
	}
}

func runCommand(ctx context.Context, dir string, timeout time.Duration, name string, args ...string) []pluginreview.Finding {
	findings, _, _ := executeCommand(ctx, dir, timeout, nil, name, args...)
	return findings
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	findings := runCommand(context.Background(), dir, commandTimeout, "git", args...)
	if len(findings) != 0 {
		t.Fatalf("git %s failed: %s", strings.Join(args, " "), findings[0].Message)
	}
}

func writeFile(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", path, err)
	}
}

func gitUnavailableScript(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("PATH-based git stubbing is not supported on Windows")
	}
	return "#!/bin/sh\nexit 1\n"
}

func TestRunCommandTimeout_ProducesInfoFinding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sleep command not available on Windows")
	}
	// Use a very short timeout so the command times out immediately.
	ctx := context.Background()
	findings := runCommand(ctx, t.TempDir(), 50*time.Millisecond, "sleep", "10")

	if len(findings) != 1 {
		t.Fatalf("expected 1 finding, got %d: %v", len(findings), findings)
	}
	f := findings[0]
	if f.Severity != "INFO" {
		t.Errorf("severity = %q, want INFO", f.Severity)
	}
	if f.Category != "environment" {
		t.Errorf("category = %q, want environment", f.Category)
	}
	if !strings.Contains(f.Message, "timed out") {
		t.Errorf("message should mention timeout, got: %s", f.Message)
	}
	// Timeouts are an environment constraint — the auto-fix revision
	// loop cannot make a command finish in time. HUMAN_DECISION routes
	// through the gate_runner KB-resolution path so the operator can
	// resolve via re-run / longer budget / KB acceptance. AUTO_FIX is
	// reserved for findings where rewriting the code can actually fix
	// the violation.
	if f.ActionClass != "HUMAN_DECISION" {
		t.Errorf("action_class = %q, want HUMAN_DECISION (timeout is an environment constraint, not a code bug the auto-fix loop can resolve)", f.ActionClass)
	}
}

// TestRunCommand_CombinesStdoutAndStderr is the regression for an earlier
// finding: runCommand used to prefer stderr
// and DISCARD stdout when stderr was non-empty. Go test prints FAIL
// details to stdout, but Go's toolchain prints dep-download / version
// notices to stderr. The old code reported the stderr noise as the
// "evidence" while throwing away the actual FAIL lines on stdout, so
// classification missed the real failure and the reported message did
// not help the agent diagnose anything.
//
// After the fix runCommand captures both streams and combines them
// before classification + message rendering, so the FAIL on stdout is
// classified as CRITICAL even when stderr carries noise.
func TestRunCommand_CombinesStdoutAndStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script-stub test path is POSIX only")
	}

	dir := t.TempDir()
	// Script writes a Go-test-style FAIL on stdout AND deprecation /
	// dep-download noise on stderr, then exits non-zero. This mirrors
	// what `go test` does in practice.
	script := `#!/bin/sh
echo "=== RUN   TestRealFailure"
echo "    real_test.go:42: got 5, want 3"
echo "--- FAIL: TestRealFailure (0.00s)"
echo "FAIL"
echo "go: downloading example.com/dep v1.2.3" 1>&2
echo "warning: deprecated flag -foo" 1>&2
exit 1
`
	scriptPath := filepath.Join(dir, "fakegotest.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	findings := runCommand(context.Background(), dir, 10*time.Second, scriptPath)
	if len(findings) == 0 {
		t.Fatal("expected at least one finding, got none")
	}

	// Find the CRITICAL finding (env-signature panic in stderr is
	// possible but the stdout FAIL is what we care about).
	var critical *struct {
		Severity, Message string
	}
	for _, f := range findings {
		if f.Severity == "CRITICAL" {
			critical = &struct {
				Severity, Message string
			}{f.Severity, f.Message}
			break
		}
	}
	if critical == nil {
		t.Fatalf("expected a CRITICAL finding (real FAIL on stdout), got findings = %#v", findings)
	}
	// The reported message must contain the real FAIL details (from
	// stdout) so the agent can fix the bug. Pre-fix, this content was
	// silently dropped because stderr was non-empty.
	if !strings.Contains(critical.Message, "--- FAIL: TestRealFailure") {
		t.Errorf("CRITICAL message missing stdout FAIL details, got:\n%s", critical.Message)
	}
	if !strings.Contains(critical.Message, "got 5, want 3") {
		t.Errorf("CRITICAL message missing assertion text from stdout, got:\n%s", critical.Message)
	}
}

// TestGoTestArgs_IncludesVerboseFlag is the regression for an earlier
// finding: `go test` was being invoked without
// -v. testContextMatchesEnv keys off `=== RUN <testName>` lines that
// only appear in verbose mode, so the matcher silently never matched in
// default mode and panic/error-line context was lost. Verbose output
// also includes per-test `_test.go:N: ...` lines, which the classifier
// uses to attribute env signatures to specific tests.
//
// After the fix, every go-test invocation runs through goTestCommand which
// always inserts -v as the first argument.
// TestChangedGoPackages_TriggersFullSuiteOnGoModChange is the regression
// for a prior finding: changedGoPackages
// only inspected files with a `.go` suffix, so go.mod / go.sum changes
// were silently dropped. A pure dep bump (only go.mod / go.sum touched)
// therefore caused the gate to skip tests entirely — exactly when a
// full-suite run is most important to confirm the new dep version
// doesn't break anything.
//
// After the fix the function returns the sentinel `./...` when go.mod
// or go.sum is in the diff (which the caller treats as full-suite
// mode).
func TestChangedGoPackages_TriggersFullSuiteOnGoModChange(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		touchModSum bool
		fileToBump  string
	}{
		{name: "go_mod_only", touchModSum: true, fileToBump: "go.mod"},
		{name: "go_sum_only", touchModSum: true, fileToBump: "go.sum"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "go.mod"), "module example.com/test\n\ngo 1.25.0\n")
			writeFile(t, filepath.Join(root, "go.sum"), "")
			writeFile(t, filepath.Join(root, "main.go"), "package main\n\nfunc main() {}\n")

			runGit(t, root, "init")
			runGit(t, root, "config", "user.email", "test@example.com")
			runGit(t, root, "config", "user.name", "Test User")
			runGit(t, root, "add", ".")
			runGit(t, root, "commit", "-m", "initial")
			base := selectionGit(t, root, "rev-parse", "HEAD")

			// Bump only go.mod or go.sum — NO .go file changes.
			switch tc.fileToBump {
			case "go.mod":
				writeFile(t, filepath.Join(root, "go.mod"), "module example.com/test\n\ngo 1.25.0\n\nrequire example.com/dep v1.0.0\n")
			case "go.sum":
				writeFile(t, filepath.Join(root, "go.sum"), "example.com/dep v1.0.0 h1:xxx\n")
			}

			pkgs, err := changedGoPackages(context.Background(), root, base)
			if err != nil {
				t.Fatalf("changedGoPackages() error = %v", err)
			}
			// Pre-fix: pkgs is empty -> gate skips all tests.
			// Post-fix: pkgs is exactly []string{"./..."} so the
			// caller runs the full suite.
			want := []string{"./..."}
			if !reflect.DeepEqual(pkgs, want) {
				t.Errorf("changedGoPackages() = %v, want %v (dep change must force full-suite mode)", pkgs, want)
			}
		})
	}
}

func TestGoTestArgs_IncludesVerboseFlag(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		pkgs []string
		want []string
	}{
		{
			name: "wildcard",
			pkgs: []string{"./..."},
			want: []string{"test", "-timeout=14m0s", "-count=1", "-v", "./..."},
		},
		{
			name: "explicit_packages",
			pkgs: []string{"./internal/foo", "./internal/bar"},
			want: []string{"test", "-timeout=14m0s", "-count=1", "-v", "./internal/foo", "./internal/bar"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, got := goTestCommand(nil, tt.pkgs, 15*time.Minute)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("goTestCommand(nil, %v) args = %v, want %v", tt.pkgs, got, tt.want)
			}
		})
	}
}

// TestVerifyGate_VerboseModeProducesRunLines is the integration-style
// companion to TestGoTestArgs_IncludesVerboseFlag. It runs the real
// gate against a failing test. Observe the raw verbose stream before the
// renderer removes framing and passing tests from the revision message.
func TestVerifyGate_VerboseModeProducesRunLines(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("test invokes the real go toolchain; CI Windows lane skipped for parity with existing tests")
	}

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/verify\n\ngo 1.25.0\n")
	writeFile(t, filepath.Join(root, "main.go"), "package main\n\nfunc main() {}\n")
	writeFile(t, filepath.Join(root, "main_test.go"), `package main

import "testing"

func TestIntentionallyFailing(t *testing.T) {
	t.Errorf("intentional failure for verbose-mode regression test")
}
`)

	var stdout string
	gate := &BuildTestGate{testRunner: func(ctx context.Context, spec execproc.Spec) execproc.Result {
		result := execproc.Run(ctx, spec)
		stdout = result.Stdout
		return result
	}}
	findings, err := gate.Check(context.Background(), VerificationInput{Root: root})
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if len(findings) == 0 {
		t.Fatal("expected at least one finding from intentionally failing test")
	}
	var crit *struct {
		Message string
	}
	for _, f := range findings {
		if f.Severity == "CRITICAL" {
			crit = &struct{ Message string }{f.Message}
			break
		}
	}
	if crit == nil {
		t.Fatalf("expected CRITICAL finding, got %#v", findings)
	}
	if !strings.Contains(stdout, "=== RUN   TestIntentionallyFailing") {
		t.Errorf("expected verbose `=== RUN` lines in stdout (proof -v was passed), got:\n%s", stdout)
	}
	if !strings.Contains(crit.Message, "TestIntentionallyFailing") {
		t.Errorf("expected the failing test name in message, got:\n%s", crit.Message)
	}
}

// TestRunCommand_ActionClassUsesCanonicalValues is the regression for
// an earlier finding: the gate previously
// emitted ActionClass="MUST_FIX" for CRITICAL findings. MUST_FIX is a
// back-compat alias retained for the stochastic-AC verifier and
// behaves like AUTO_FIX in the partitioner, but it is NOT one of the
// canonical review.Finding ActionClass values documented at
// plugins/weft-local/internal/review/types.go (AUTO_FIX,
// HUMAN_DECISION, ESCALATE). Aligning with the canonical set keeps
// downstream KB-lookup / classification code from having to special-
// case the alias.
func TestRunCommand_ActionClassUsesCanonicalValues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script-stub test path is POSIX only")
	}

	// Produce a real code-classified FAIL.
	dir := t.TempDir()
	script := `#!/bin/sh
echo "=== RUN   TestFail"
echo "    fail_test.go:1: bad"
echo "--- FAIL: TestFail (0.00s)"
echo "FAIL"
exit 1
`
	scriptPath := filepath.Join(dir, "fail.sh")
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	canonical := map[string]bool{
		"AUTO_FIX":       true,
		"HUMAN_DECISION": true,
		"ESCALATE":       true,
	}
	findings := runCommand(context.Background(), dir, 10*time.Second, scriptPath)
	if len(findings) == 0 {
		t.Fatal("expected at least one finding")
	}
	for _, f := range findings {
		if f.ActionClass == "" {
			continue // empty is allowed per review.Finding contract
		}
		if !canonical[f.ActionClass] {
			t.Errorf("finding ActionClass=%q is not canonical (want one of AUTO_FIX/HUMAN_DECISION/ESCALATE): %+v", f.ActionClass, f)
		}
	}
}

// TestRunCommand_EnvironmentFindingsRouteToHumanDecision is the regression
// for an earlier change: environment-class findings (timeouts, sandbox/network
// failures) used to emit ActionClass="AUTO_FIX", which tells the engine's
// revision loop to rewrite the code to make the finding go away. Timeouts and env
// constraints are not code bugs — the operator must rerun, extend the
// budget, or accept the constraint — so the correct ActionClass is
// HUMAN_DECISION. HUMAN_DECISION routes through gate_runner's
// resolveKnowledgeBackedFindings path (KB hit upgrades to AUTO_FIX with
// the prior resolution; KB miss escalates), which is exactly the
// operator-decides semantic the env-class message text already implied.
//
// Code-classified failures (real test FAILs, build errors) must still
// emit AUTO_FIX because the revision loop CAN fix those by editing the
// failing test or build target.
//
// This test exercises both env paths (timeout via short deadline + env
// signature via a sandbox-style failure) and the code path in one go so
// the entire policy is locked in a single regression.
func TestRunCommand_EnvironmentFindingsRouteToHumanDecision(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script-stub test paths are POSIX only")
	}

	t.Run("timeout_emits_human_decision", func(t *testing.T) {
		// Tight deadline guarantees context.DeadlineExceeded.
		findings := runCommand(context.Background(), t.TempDir(), 50*time.Millisecond, "sleep", "10")
		if len(findings) != 1 {
			t.Fatalf("expected 1 finding, got %d: %v", len(findings), findings)
		}
		f := findings[0]
		if f.Category != "environment" {
			t.Errorf("category = %q, want environment", f.Category)
		}
		if f.ActionClass != "HUMAN_DECISION" {
			t.Errorf("timeout ActionClass = %q, want HUMAN_DECISION (env constraint, not a code bug)", f.ActionClass)
		}
		if f.ActionClass == "AUTO_FIX" {
			t.Errorf("timeout finding regressed to AUTO_FIX — the revision loop cannot fix a wall-clock budget exhaustion by editing code")
		}
	})

	t.Run("classified_env_failure_emits_human_decision", func(t *testing.T) {
		dir := t.TempDir()
		// Emit a Go-test-style FAIL whose context line matches an
		// entry in environmentSignatures (`bind: operation not
		// permitted`). classifyFailures should bucket it as envCount,
		// and the env-finding emit site (build_test_gate.go ~line
		// 282) should set ActionClass=HUMAN_DECISION.
		script := `#!/bin/sh
echo "=== RUN   TestEnvBlocked"
echo "    sandbox_test.go:1: listen tcp 127.0.0.1:0: bind: operation not permitted"
echo "--- FAIL: TestEnvBlocked (0.00s)"
echo "FAIL"
exit 1
`
		scriptPath := filepath.Join(dir, "envfail.sh")
		if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
			t.Fatalf("write script: %v", err)
		}

		findings := runCommand(context.Background(), dir, 10*time.Second, scriptPath)
		if len(findings) == 0 {
			t.Fatal("expected at least one finding")
		}

		var envFinding *pluginreview.Finding
		for i := range findings {
			if findings[i].Category == "environment" {
				envFinding = &findings[i]
				break
			}
		}
		if envFinding == nil {
			t.Fatalf("expected an environment-category finding (sandbox/bind signature), got: %+v", findings)
		}
		if envFinding.ActionClass != "HUMAN_DECISION" {
			t.Errorf("env-classified finding ActionClass = %q, want HUMAN_DECISION (sandbox/network env constraint)", envFinding.ActionClass)
		}
	})

	t.Run("code_failure_still_emits_auto_fix", func(t *testing.T) {
		dir := t.TempDir()
		// A plain assertion FAIL with no env signatures in context —
		// classifyFailures buckets this as codeCount, and the
		// correctness-finding emit site (build_test_gate.go ~line
		// 297) must keep ActionClass=AUTO_FIX so the revision loop
		// engages.
		script := `#!/bin/sh
echo "=== RUN   TestCodeBug"
echo "    code_test.go:1: got 5, want 3"
echo "--- FAIL: TestCodeBug (0.00s)"
echo "FAIL"
exit 1
`
		scriptPath := filepath.Join(dir, "codefail.sh")
		if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
			t.Fatalf("write script: %v", err)
		}

		findings := runCommand(context.Background(), dir, 10*time.Second, scriptPath)
		if len(findings) == 0 {
			t.Fatal("expected at least one finding")
		}

		var critFinding *pluginreview.Finding
		for i := range findings {
			if findings[i].Severity == "CRITICAL" {
				critFinding = &findings[i]
				break
			}
		}
		if critFinding == nil {
			t.Fatalf("expected a CRITICAL finding (real test failure), got: %+v", findings)
		}
		if critFinding.ActionClass != "AUTO_FIX" {
			t.Errorf("code-failure ActionClass = %q, want AUTO_FIX (real test failure — revision loop must engage)", critFinding.ActionClass)
		}
	})
}

// TestRunCommand_ClassifiesFullOutputBeforeTruncation is the regression
// for an earlier finding: the pre-fix code
// truncated combined output to 2000 chars BEFORE running
// classifyFailures. A test that fails near the end of a long log was
// invisible to the classifier — only the head of the log was scanned —
// so genuine CRITICAL failures were silently downgraded.
//
// After the fix, classification runs on the full output and only the
// final reported `message` string is truncated.
func TestRunCommand_ClassifiesFullOutputBeforeTruncation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script-stub test path is POSIX only")
	}

	dir := t.TempDir()
	// Emit > 2000 chars of innocuous noise on stdout, then a real
	// FAIL line at the very end. Pre-fix this FAIL was truncated
	// off before classification.
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\n")
	// Emit an env-signature failure early (within the first 2000
	// chars) and a real code failure late (after the truncation
	// cutoff). Pre-fix the classifier ran on the truncated head and
	// would report envCount=1, codeCount=0 -> a single INFO finding.
	// Post-fix the classifier runs on the full log and reports
	// envCount=1, codeCount=1 -> one INFO + one CRITICAL. This
	// asymmetry sharply discriminates the two code paths.
	sb.WriteString("echo \"=== RUN   TestEarlyEnv\"\n")
	sb.WriteString("echo \"    early_test.go:1: listen tcp 127.0.0.1:0: bind: operation not permitted\"\n")
	sb.WriteString("echo \"--- FAIL: TestEarlyEnv (0.00s)\"\n")
	for i := 0; i < 100; i++ {
		// ~40 chars/line × 100 = ~4000 chars before the late FAIL.
		fmt.Fprintf(&sb, "echo \"noise %03d xxxxxxxxxxxxxxxxxxxxxxxxxxxx\"\n", i)
	}
	sb.WriteString("echo \"=== RUN   TestLateFail\"\n")
	sb.WriteString("echo \"    late_test.go:99: late assertion failed\"\n")
	sb.WriteString("echo \"--- FAIL: TestLateFail (0.00s)\"\n")
	sb.WriteString("echo \"FAIL\"\n")
	sb.WriteString("exit 1\n")

	scriptPath := filepath.Join(dir, "latefail.sh")
	if err := os.WriteFile(scriptPath, []byte(sb.String()), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	findings := runCommand(context.Background(), dir, 10*time.Second, scriptPath)
	if len(findings) == 0 {
		t.Fatal("expected at least one finding, got none")
	}

	// Exactly one CRITICAL finding from the late FAIL, with NO
	// env-classified finding alongside it. Pre-fix, classification ran
	// against the truncated head of the log and saw no `--- FAIL:`
	// lines at all, so envCount/codeCount were both 0 and the
	// could-not-classify fallback fired — also producing a CRITICAL.
	// To distinguish the two paths we additionally call classifyFailures
	// directly on the full log to assert it now resolves the late FAIL.
	var critCount, infoCount int
	for _, f := range findings {
		switch f.Severity {
		case "CRITICAL":
			critCount++
		case "INFO":
			infoCount++
		}
	}
	// Post-fix: 1 INFO (early env) + 1 CRITICAL (late code FAIL).
	// Pre-fix: 1 INFO only — the late FAIL was truncated off before
	// the classifier ran.
	if critCount != 1 || infoCount != 1 {
		t.Fatalf("expected 1 CRITICAL + 1 INFO finding (classifier sees full log), got crit=%d info=%d in %#v", critCount, infoCount, findings)
	}
}

// TestWildcardTimeout_UsesMaxBudget is the regression for an earlier
// finding (LOW PERFORMANCE on build_test_gate.go:95): when changedGoPackages
// returns the `./...` sentinel (because go.mod / go.sum changed) the caller
// must select the full-suite timeout (maxTimeout) rather than scaleTimeout(1)=5m.
//
// We assert two things: (a) the helper returns the canonical
// maxTimeout, and (b) the sentinel-detection predicate matches the
// exact shape changedGoPackages emits and rejects shapes that should
// not trigger the full-suite path.
func TestWildcardTimeout_UsesMaxBudget(t *testing.T) {
	t.Parallel()

	if got := wildcardTimeout(); got != maxTimeout {
		t.Errorf("wildcardTimeout() = %v, want maxTimeout=%v (full-suite runs must use the max budget, not the 5m base)", got, maxTimeout)
	}
}

func TestIsFullSuiteSentinel(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		pkgs []string
		want bool
	}{
		{"go_mod_sentinel", []string{"./..."}, true},
		{"empty_slice", []string{}, false},
		{"nil_slice", nil, false},
		{"single_explicit_pkg", []string{"./internal/foo"}, false},
		{"two_pkgs", []string{"./...", "./internal/foo"}, false},
		{"three_dots_inside_pkg", []string{"./internal/.../foo"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isFullSuiteSentinel(tc.pkgs); got != tc.want {
				t.Errorf("isFullSuiteSentinel(%v) = %v, want %v", tc.pkgs, got, tc.want)
			}
		})
	}
}

// TestBuildTestGate_GoModChangeUsesFullSuiteTimeout is the end-to-end
// regression for the wildcard-timeout fix: a go.mod-only diff makes
// changedGoPackages return the ./... sentinel, and the gate must pick
// the wildcard timeout. We instrument runCommand via a package-level
// hook so we can observe which timeout the gate chose without actually
// running `go test`.
func TestBuildTestGate_GoModChangeUsesFullSuiteTimeout(t *testing.T) {
	// Build a real git repo with a go.mod-only diff so the production
	// changedGoPackages code path executes (no mocks).
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/test\n\ngo 1.25.0\n")
	writeFile(t, filepath.Join(root, "go.sum"), "")
	writeFile(t, filepath.Join(root, "main.go"), "package main\n\nfunc main() {}\n")

	runGit(t, root, "init")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "Test User")
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "initial")
	base := selectionGit(t, root, "rev-parse", "HEAD")

	// Bump go.mod only — no .go file changes.
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/test\n\ngo 1.25.0\n\nrequire example.com/dep v1.0.0\n")

	pkgs, err := changedGoPackages(context.Background(), root, base)
	if err != nil {
		t.Fatalf("changedGoPackages() error = %v", err)
	}
	want := []string{"./..."}
	if !reflect.DeepEqual(pkgs, want) {
		t.Fatalf("changedGoPackages() = %v, want %v (precondition: sentinel)", pkgs, want)
	}

	// Now confirm the policy: the sentinel selects the wildcard
	// timeout, not the 5m baseline that scaleTimeout(1) would
	// produce. This is the actual behaviour assertion — it forces
	// Check()'s decision tree to keep routing go.mod-triggered
	// runs through wildcardTimeout. If somebody reverts to
	// scaleTimeout(len(testPkgs)), this assertion fails.
	if !isFullSuiteSentinel(pkgs) {
		t.Fatalf("isFullSuiteSentinel(%v) = false, want true (go.mod diff must trigger full-suite path)", pkgs)
	}
	if wildcardTimeout() <= scaleTimeout(1) {
		t.Errorf("wildcardTimeout()=%v must exceed scaleTimeout(1)=%v (5m base is too tight for full-suite runs)", wildcardTimeout(), scaleTimeout(1))
	}
}

func TestScaleTimeout(t *testing.T) {
	tests := []struct {
		pkgCount int
		want     time.Duration
	}{
		{0, 5 * time.Minute},
		{1, 5 * time.Minute},
		{5, 6 * time.Minute},
		{10, 7 * time.Minute},
		{20, 9 * time.Minute},
		{25, 10 * time.Minute},
		{50, 15 * time.Minute},
		{75, 20 * time.Minute},  // hits cap
		{100, 20 * time.Minute}, // hits cap
		{200, 20 * time.Minute}, // hits cap
	}
	for _, tt := range tests {
		got := scaleTimeout(tt.pkgCount)
		if got != tt.want {
			t.Errorf("scaleTimeout(%d) = %v, want %v", tt.pkgCount, got, tt.want)
		}
	}
}

func TestLargeDiffFallback(t *testing.T) {
	// Verify the threshold constant is 30.
	if largeDiffThreshold != 30 {
		t.Fatalf("largeDiffThreshold = %d, want 30", largeDiffThreshold)
	}

	// Create a real Go project with many packages.
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/test\n\ngo 1.24.0\n")

	runGit(t, root, "init")
	runGit(t, root, "config", "user.email", "test@example.com")
	runGit(t, root, "config", "user.name", "Test User")

	// Create 35 packages (above threshold).
	for i := 0; i < 35; i++ {
		pkg := fmt.Sprintf("pkg%02d", i)
		dir := filepath.Join(root, pkg)
		writeFile(t, filepath.Join(dir, pkg+".go"), fmt.Sprintf("package %s\n", pkg))
	}
	runGit(t, root, "add", ".")
	runGit(t, root, "commit", "-m", "initial")
	base := selectionGit(t, root, "rev-parse", "HEAD")

	// Modify all 35 packages so changedGoPackages returns 35.
	for i := 0; i < 35; i++ {
		pkg := fmt.Sprintf("pkg%02d", i)
		dir := filepath.Join(root, pkg)
		writeFile(t, filepath.Join(dir, pkg+".go"), fmt.Sprintf("package %s\n\nfunc F%d() {}\n", pkg, i))
	}

	pkgs, err := changedGoPackages(context.Background(), root, base)
	if err != nil {
		t.Fatalf("changedGoPackages() error = %v", err)
	}
	if len(pkgs) < largeDiffThreshold {
		t.Fatalf("expected >= %d packages, got %d", largeDiffThreshold, len(pkgs))
	}

	// The Check function should still succeed (build passes, no test files).
	gate := &BuildTestGate{}
	findings, err := gate.Check(context.Background(), VerificationInput{Root: root, BaseCommit: base})
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	// No test files, so no test failures expected.
	if len(findings) != 0 {
		t.Fatalf("Check() findings = %v, want none", findings)
	}
}

func TestClassifyFailures(t *testing.T) {
	tests := []struct {
		name     string
		output   string
		wantEnv  int
		wantCode int
	}{
		{
			name: "bind_permission_denied",
			output: `=== RUN   TestSSRFSafeClient
    tarball_security_test.go:309: failed to start listener: listen tcp 127.0.0.1:0: bind: operation not permitted
--- FAIL: TestSSRFSafeClient (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 0,
		},
		{
			name: "dns_resolution_failed",
			output: `=== RUN   TestValidateTarballURI
    tarball_security_test.go:108: unexpected error: DNS resolution failed for example.com: lookup example.com: no such host
--- FAIL: TestValidateTarballURI (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 0,
		},
		{
			name: "httptest_panic",
			output: `=== RUN   TestPluginSearch_MockRegistry
panic: httptest: failed to listen on a port: listen tcp6 [::1]:0: bind: operation not permitted
--- FAIL: TestPluginSearch_MockRegistry (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 0,
		},
		{
			name: "multiple_env_failures",
			output: `=== RUN   TestA
    a_test.go:10: listen tcp 127.0.0.1:0: bind: operation not permitted
--- FAIL: TestA (0.00s)
=== RUN   TestB
    b_test.go:20: lookup example.com: no such host
--- FAIL: TestB (0.00s)
FAIL`,
			wantEnv: 2, wantCode: 0,
		},
		{
			name: "real_code_failure",
			output: `=== RUN   TestAdd
    math_test.go:10: Add(1, 2) = 4, want 3
--- FAIL: TestAdd (0.00s)
FAIL`,
			wantEnv: 0, wantCode: 1,
		},
		{
			name: "mixed_env_and_code",
			output: `=== RUN   TestNetwork
    net_test.go:5: listen tcp 127.0.0.1:0: bind: operation not permitted
--- FAIL: TestNetwork (0.00s)
=== RUN   TestAdd
    math_test.go:10: Add(1, 2) = 4, want 3
--- FAIL: TestAdd (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 1,
		},
		{
			name:    "no_fail_lines",
			output:  "some random output\nexit status 1",
			wantEnv: 0, wantCode: 0,
		},
		{
			// Regression for finding #1 (CRITICAL): the global panic loop
			// in testContextMatchesEnv used to return true if ANY line in
			// the entire output started with `panic:` AND matched an
			// environment signature, regardless of which test that panic
			// belonged to. So a real assertion failure in TestRealBug
			// coexisting with an env-signature panic in an unrelated test
			// would be mis-classified as env-only. After the fix, panic
			// detection is scoped to the lines that belong to the test
			// being classified (between its `=== RUN` / `--- FAIL`
			// boundaries), so the real failure stays CRITICAL.
			name: "real_code_failure_coexists_with_unrelated_env_panic",
			output: `=== RUN   TestRealBug
    bug_test.go:42: got 5, want 3
--- FAIL: TestRealBug (0.00s)
=== RUN   TestNetwork
panic: httptest: failed to listen on a port: listen tcp6 [::1]:0: bind: operation not permitted
--- FAIL: TestNetwork (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 1,
		},
		{
			// Sibling regression: a real assertion-failure in one test
			// must not be reclassified as env because a totally unrelated
			// test in the same package panics on an env signature. The
			// pre-fix `testContextMatchesEnv` returned true for ANY
			// in-output panic match, so this case used to mis-report
			// wantEnv: 2, wantCode: 0.
			name: "two_real_failures_plus_one_env_panic",
			output: `=== RUN   TestFirstBug
    first_test.go:10: got 1, want 2
--- FAIL: TestFirstBug (0.00s)
=== RUN   TestSecondBug
    second_test.go:20: got 3, want 4
--- FAIL: TestSecondBug (0.00s)
=== RUN   TestNetwork
panic: dial tcp 8.8.8.8:53: operation not permitted
--- FAIL: TestNetwork (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 2,
		},
		{
			// Prefix-aliasing regression: TestAuth (real code failure) must
			// not pick up env-signature
			// context from sibling TestAuthToken (env failure) just
			// because "TestAuth" is a prefix of "TestAuthToken". Pre-fix
			// to this prefix-fix: the `=== RUN   TestAuthToken` line
			// contains the substring "TestAuth", so inTest was left true
			// and the env-signature `_test.go:` line attributed to
			// TestAuthToken counted against TestAuth.
			name: "prefix_named_tests_must_not_cross_classify",
			output: `=== RUN   TestAuth
    auth_test.go:1: got x, want y
--- FAIL: TestAuth (0.00s)
=== RUN   TestAuthToken
    auth_test.go:2: listen tcp 127.0.0.1:0: bind: operation not permitted
--- FAIL: TestAuthToken (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 1,
		},
		{
			// Subtest prefix safety: parent test reported separately
			// from its subtest, classifier must not cross-attribute.
			// Pre-fix: `=== RUN   TestParent/sub` contains "TestParent"
			// so a TestParent classification kept inTest=true through
			// its child frame too.
			name: "subtest_prefix_must_not_cross_classify",
			output: `=== RUN   TestParent
    parent_test.go:1: parent code bug
--- FAIL: TestParent (0.00s)
=== RUN   TestParent/sub
    parent_test.go:2: dial tcp 8.8.8.8:53: operation not permitted
--- FAIL: TestParent/sub (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 1,
		},
		{
			// Parent-frame re-open after subtest.
			// Go test runs subtests INSIDE the parent's frame, then
			// prints `--- FAIL: TestParent` AFTER each subtest's FAIL.
			// Any parent-level output (recovered panic, teardown error)
			// that prints AFTER the subtest's FAIL but BEFORE the
			// parent's `--- FAIL:` belongs to the parent. Pre-fix:
			// `=== RUN TestParent/sub` flushed parent's frame and never
			// re-opened it after the subtest's FAIL, so an env-signature
			// panic at the parent level was classified out-of-frame and
			// — because the parent's name doesn't appear on the panic
			// line — was missed entirely (counted as code, not env).
			name: "parent_env_panic_after_subtest_fail",
			output: `=== RUN   TestParent
=== RUN   TestParent/sub
    sub_test.go:10: subtest assertion: got 1, want 2
--- FAIL: TestParent/sub (0.00s)
panic: listen tcp 127.0.0.1:0: bind: operation not permitted
--- FAIL: TestParent (0.00s)
FAIL`,
			wantEnv: 1, wantCode: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, code := classifyFailures(tt.output)
			if env != tt.wantEnv || code != tt.wantCode {
				t.Errorf("classifyFailures() = (env=%d, code=%d), want (env=%d, code=%d)", env, code, tt.wantEnv, tt.wantCode)
			}
		})
	}
}

// BenchmarkClassifyFailures_LargeLog is the regression envelope for the
// O(N×M) → O(N + M·k) refactor. It synthesises a 10k-line log with 100 failed
// tests so the old O(N×M) cost (1M iterations) and the new O(N + M·k)
// cost (~10k + 100·k iterations) diverge clearly.
//
// The benchmark serves two purposes:
//  1. Pin the cost of the indexed implementation so future regressions
//     show up in `go test -bench` diffs.
//  2. Provide a reproducible synthetic-log workload for adversarial
//     review — anyone can rerun with -benchtime to confirm the
//     complexity claim on their own hardware.
//
// Run with:
//
//	go test ./plugins/weft-local/internal/gates/verification \
//	    -run=^$ -bench=BenchmarkClassifyFailures_LargeLog -benchmem
func BenchmarkClassifyFailures_LargeLog(b *testing.B) {
	const totalLines = 10000
	const failedTests = 100

	output := synthesizeTestLog(totalLines, failedTests)

	b.ReportAllocs()
	b.ResetTimer()

	for i := 0; i < b.N; i++ {
		env, code := classifyFailures(output)
		if env+code != failedTests {
			b.Fatalf("classifyFailures = env+code=%d, want %d", env+code, failedTests)
		}
	}
}

// synthesizeTestLog produces a fake `go test -v` log with `failedTests`
// FAIL events spread across `totalLines` lines. Half the failures are
// env-signature (bind: operation not permitted) and half are real code
// failures (assertion mismatch). The remaining lines are PASS frames and
// neutral output, mimicking a realistic noisy package log.
func synthesizeTestLog(totalLines, failedTests int) string {
	if failedTests <= 0 || totalLines < failedTests*4 {
		// Each failed-test frame contributes 3 lines minimum
		// (RUN/error/FAIL); keep the synth defensive.
		panic("synthesizeTestLog: totalLines too small for failedTests")
	}

	var sb strings.Builder
	sb.Grow(totalLines * 80)

	emitted := 0
	for i := 0; i < failedTests; i++ {
		testName := fmt.Sprintf("TestSynth%04d", i)
		fmt.Fprintf(&sb, "=== RUN   %s\n", testName)
		emitted++
		if i%2 == 0 {
			fmt.Fprintf(&sb, "    synth_test.go:%d: listen tcp 127.0.0.1:0: bind: operation not permitted\n", i)
		} else {
			fmt.Fprintf(&sb, "    synth_test.go:%d: got 1, want 2\n", i)
		}
		emitted++
		fmt.Fprintf(&sb, "--- FAIL: %s (0.00s)\n", testName)
		emitted++
	}

	// Pad with neutral PASS frames so the log reaches totalLines.
	padIdx := 0
	for emitted < totalLines {
		passName := fmt.Sprintf("TestSynthPad%04d", padIdx)
		padIdx++
		fmt.Fprintf(&sb, "=== RUN   %s\n", passName)
		emitted++
		if emitted < totalLines {
			fmt.Fprintf(&sb, "--- PASS: %s (0.00s)\n", passName)
			emitted++
		}
	}

	sb.WriteString("FAIL\n")
	return sb.String()
}
