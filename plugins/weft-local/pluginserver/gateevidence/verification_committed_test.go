//go:build unix

package gateevidence_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/gates/verification"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/evidencefixture"
	"wefthq.dev/weft/plugins/weft-local/runtimegates"
)

// Record only gate-level invocations. Toolchain switching and nested Go commands
// inherit the guard and delegate to the absolute bootstrap Go without recording
// another gate command. Do not change GOTOOLCHAIN or Go's internal switch flags.
func verificationGoRecorder(t *testing.T) func() string {
	t.Helper()
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	realGo, err = filepath.Abs(realGo)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "commands")
	t.Setenv("VERIFICATION_GO_NESTED", "")
	t.Setenv("VERIFICATION_REAL_GO", realGo)
	t.Setenv("VERIFICATION_GO_LOG", log)
	runEvidenceWrite(t, dir, "go", `#!/bin/sh
if [ "${VERIFICATION_GO_NESTED:-}" = 1 ]; then
 exec "$VERIFICATION_REAL_GO" "$@"
fi
export VERIFICATION_GO_NESTED=1
printf '%s\t%s\n' "$PWD" "$*" >> "$VERIFICATION_GO_LOG"
"$VERIFICATION_REAL_GO" "$@"
result=$?
printf 'exit\t%s\n' "$result" >> "$VERIFICATION_GO_LOG"
exit "$result"
`)
	if err := os.Chmod(filepath.Join(dir, "go"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() string {
		b, err := os.ReadFile(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return string(b)
	}
}

type verificationCommitEngine struct {
	t          *testing.T
	fail       bool
	base, root string
}

func (e *verificationCommitEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.root = ws.RootDir
	if ws.ManagedIdentity == nil || ws.ManagedIdentity.BaseCommit != e.base {
		return gate.StageOutput{}, fmt.Errorf("incorrect acquisition base")
	}
	assertion := ""
	if e.fail {
		assertion = `t.Fatal("committed-verification-marker")`
	}
	runEvidenceWrite(e.t, ws.RootDir, "changed/change_test.go", "package changed\nimport \"testing\"\nfunc TestCommittedResult(t *testing.T) {"+assertion+"}\n")
	runEvidenceCommit(e.t, ws.RootDir, "fixture engine result")
	head := runEvidenceGit(e.t, ws.RootDir, "rev-parse", "HEAD")
	status := runEvidenceGit(e.t, ws.RootDir, "status", "--porcelain", "--untracked-files=all")
	if head == e.base || status != "" {
		return gate.StageOutput{}, fmt.Errorf("expected committed clean result: head=%s status=%q", head, status)
	}
	runEvidenceGit(e.t, ws.RootDir, "merge-base", "--is-ancestor", e.base, head)
	e.t.Logf("committed clean workspace: base=%s head=%s status=%q", e.base, head, status)
	return gate.StageOutput{Data: "Committed the fixture result locally."}, nil
}

type committedVerificationRun struct {
	source, base, workspace, log string
	observed                     *runEvidenceProtocolRunner
	completions                  int
	err                          error
}

func runCommittedVerification(t *testing.T, fail bool) committedVerificationRun {
	t.Helper()
	// Preserve the module cache when isolating HOME: downloaded toolchains contain
	// read-only module directories and must not be left in t.TempDir's HOME.
	cache, err := exec.CommandContext(t.Context(), "go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOMODCACHE", strings.TrimSpace(string(cache)))
	runEvidenceEnvironment(t)
	source := runEvidenceSource(t)
	// Exercise automatic toolchain switching through the transparent recorder.
	runEvidenceWrite(t, source, "go.mod", "module example.invalid/run-evidence\n\ngo 1.25.0\n")
	for _, pkg := range []string{"changed", "untouched"} {
		runEvidenceWrite(t, source, pkg+"/code.go", "package "+pkg+"\n")
	}
	runEvidenceInitializeGit(t, source, false)
	base := runEvidenceGit(t, source, "rev-parse", "HEAD")
	ref := executor.LeaseRef{Token: "verification-fixture", Generation: "1"}
	baseDir := t.TempDir()
	if err := os.Chmod(baseDir, 0700); err != nil {
		t.Fatal(err)
	}
	provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{BaseDir: baseDir, SourceRoot: source, Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Minute, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	engine := &verificationCommitEngine{t: t, fail: fail, base: base}
	observed := &runEvidenceProtocolRunner{handler: gateEvaluateHandler(t, source)}
	lease := &executor.TaskLease{Run: executor.RunBinding{RunID: "verification-run", Attempt: 1, Placement: "pool", DispatchedAt: time.Now().UTC(), Lease: ref}, TaskID: "verification-task", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, RequiredEngine: "fixture", Contract: executor.TaskContract{RepoURL: source}, Workflow: &executor.WorkflowSpec{ProcessYAML: `process: {name: verification-fixture}
initial: work
states:
 - {name: work, executor_action: execute}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: work, to: [done]}
gates: {verification: {}}
gate_bindings:
 - {transition: {from: work, to: done}, gate: verification, auto: true}
`}}
	commands := verificationGoRecorder(t)
	reporter := &runEvidenceReporter{}
	runner := coreworker.NewWorkflowRunner(reporter, func(string) (executor.RuntimeEngine, error) { return engine, nil }, provider, observed)
	runErr := runner.RunWorkflow(withEvidenceFixtureGrant(t.Context(), lease), lease)
	if observed.err != nil || observed.calls != 1 {
		t.Fatalf("gate was not evaluated: calls=%d err=%v run=%v", observed.calls, observed.err, runErr)
	}
	return committedVerificationRun{
		source: source, base: base, workspace: engine.root, log: commands(),
		observed: observed, completions: reporter.complete, err: runErr,
	}
}

func TestVerificationCommittedCleanResult(t *testing.T) {
	for _, fail := range []bool{true, false} {
		name := "passing"
		if fail {
			name = "failing"
		}
		t.Run(name, func(t *testing.T) {
			run := runCommittedVerification(t, fail)
			observed, log, runErr := run.observed, run.log, run.err
			t.Logf("gate passed=%t; commands:\n%s", observed.result.Passed, log)
			if !strings.Contains(log, "\tbuild ./...\nexit\t0\n") {
				t.Fatalf("build did not succeed: %s", log)
			}
			if observed.result.Passed == fail {
				t.Fatalf("verification passed=%t, want %t; go test invocations=%d", observed.result.Passed, !fail, strings.Count(log, "\ttest "))
			}
			assertVerificationTestInvocations(t, run, fail)
			if status := runEvidenceGit(t, run.source, "status", "--porcelain", "--untracked-files=all"); status != "" {
				t.Fatalf("source checkout was dirtied: %s", status)
			}
			if run.workspace == run.source {
				t.Fatal("engine ran in source checkout")
			}
			var input coreworker.WorkflowGateInput
			raw, err := json.Marshal(observed.input)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &input); err != nil {
				t.Fatal(err)
			}
			if input.WorkspaceSnapshot == nil || input.WorkspaceSnapshot.ResultRef.BaseCommit != run.base || input.WorkspaceSnapshot.Dirty {
				t.Fatalf("lost managed snapshot: %+v", input)
			}
			if fail && (!runEvidenceHasViolation(observed.result, "correctness", "") || !strings.Contains(fmt.Sprint(observed.result.Violations), "committed-verification-marker") || run.completions != 0 || runErr == nil) {
				t.Errorf("missing test rejection or incorrectly completed: result=%+v complete=%d run=%v", observed.result, run.completions, runErr)
			}
			if !fail && (runErr != nil || run.completions != 1) {
				t.Errorf("passing control did not complete: %v", runErr)
			}
			// A rejected run retains its workspace; successful cleanup removes it.
			if !fail {
				return
			}
			// Exercise the captured envelope through both direct surfaces.
			for _, pointer := range []bool{false, true} {
				var data any = input
				if pointer {
					data = &input
				}
				r := runtimegates.NewVerificationGateRunner(run.source)
				local, err := r.RunLocal(t.Context(), "verification", gate.StageOutput{Data: data})
				if err != nil || local == nil || local.Passed == fail {
					t.Errorf("local pointer=%t: result=%+v err=%v", pointer, local, err)
				}
				result, handled, err := r.AsLocalGateFunc()(t.Context(), "verification", data)
				if err != nil || !handled || result == nil || result.Passed == fail {
					t.Errorf("orchestrated pointer=%t: result=%+v err=%v", pointer, result, err)
				}
			}
		})
	}
}

func TestVerificationBaseComparisonInvocationContract(t *testing.T) {
	run := runCommittedVerification(t, true)
	result := run.observed.result
	if result.Passed || len(result.Violations) != 1 || result.Violations[0].Type != "correctness" ||
		result.Violations[0].Severity != "CRITICAL" || !strings.Contains(result.Violations[0].Description, "committed-verification-marker") {
		t.Fatalf("want candidate-only correctness rejection, got %+v", result)
	}
	t.Log("candidate rejected for correctness")
	assertVerificationTestInvocations(t, run, true)
}

func assertVerificationTestInvocations(t *testing.T, run committedVerificationRun, failed bool) {
	t.Helper()
	var tests []string
	for line := range strings.SplitSeq(run.log, "\n") {
		_, args, _ := strings.Cut(line, "\t")
		if strings.HasPrefix(args, "test ") {
			tests = append(tests, line)
		}
	}
	count := 1
	if failed {
		count = 2
	}
	if len(tests) != count {
		t.Errorf("got %d go test invocations, want %d; commands:\n%s", len(tests), count, run.log)
		return
	}
	if want := run.workspace + "\ttest -timeout=4m30s -count=1 -v ./changed"; tests[0] != want {
		t.Errorf("candidate invocation = %q, want %q", tests[0], want)
	}
	if failed {
		dir, args, _ := strings.Cut(tests[1], "\t")
		if !filepath.IsAbs(dir) || dir == run.workspace || dir == run.source || args != "test -timeout=4m30s -count=1 -v example.invalid/run-evidence/changed" {
			t.Errorf("base invocation = %q, want go test -timeout=4m30s -count=1 -v example.invalid/run-evidence/changed in a private base directory", tests[1])
		}
	}
}

func TestVerificationManagedPrerequisites(t *testing.T) {
	for _, state := range []string{"dirty", "missing_snapshot"} {
		t.Run(state, func(t *testing.T) {
			runEvidenceEnvironment(t)
			root := runEvidenceSource(t)
			runEvidenceInitializeGit(t, root, false)
			base := runEvidenceGit(t, root, "rev-parse", "HEAD")
			input := coreworker.WorkflowGateInput{Root: root, WorkspaceManaged: true, Artifact: runEvidenceBlock(evidencefixture.ValidRunEvidencePayload)}
			if state == "dirty" {
				runEvidenceWrite(t, root, "answer.go", "package answer\nconst Answer = 2\n")
				input.WorkspaceSnapshot = &executor.WorkspaceGateSnapshot{Managed: true, Dirty: true, ResultRef: executor.WorkspaceResultRef{RepositoryCommonDir: filepath.Join(root, ".git"), Branch: "refs/heads/weft/lease/fixture", BaseCommit: base, HeadCommit: base}}
			}
			commands := verificationGoRecorder(t)
			result, err := runtimegates.NewVerificationGateRunner(root).RunLocal(t.Context(), "verification", gate.StageOutput{Data: input})
			if state == "dirty" {
				if err != nil || result == nil || result.Passed || !runEvidenceHasViolation(*result, "completion_evidence", "managed run has uncommitted changes: commit changes locally before gate evaluation") {
					t.Fatalf("managed dirty input did not refuse production: result=%+v err=%v", result, err)
				}
			} else if err == nil {
				t.Fatalf("missing managed snapshot did not refuse: %+v", result)
			}
			if log := commands(); log != "" {
				t.Fatalf("managed prerequisite ran commands: %s", log)
			}
		})
	}
}

func TestVerificationStandaloneDirtyWork(t *testing.T) {
	for _, surface := range []string{"protocol", "local", "orchestrator"} {
		t.Run(surface, func(t *testing.T) {
			runEvidenceEnvironment(t)
			root := runEvidenceSource(t)
			runEvidenceInitializeGit(t, root, false)
			runEvidenceWrite(t, root, "answer_test.go", "package answer\nimport \"testing\"\nfunc TestDirty(t *testing.T) { t.Fatal(\"standalone-dirty-marker\") }\n")
			commands := verificationGoRecorder(t)
			result := runEvidenceStandalone(t, "verification", surface, root)
			if result.Passed || !runEvidenceHasViolation(result, "standalone_check_verdict", "standalone check verdict, not evidence of work") {
				t.Fatalf("dirty standalone verdict/label incorrect: %+v", result)
			}
			if !strings.Contains(commands(), "\ttest -timeout=19m0s -count=1 -v ./...\n") || !strings.Contains(fmt.Sprint(result.Violations), "standalone-dirty-marker") {
				t.Fatalf("standalone dirty failure did not execute full suite: commands=%s result=%+v", commands(), result)
			}
		})
	}
}

func TestPrefixManagedPlacements(t *testing.T) {
	runEvidenceEnvironment(t)
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	for _, placement := range []string{"adhoc", "pool"} {
		t.Run(placement, func(t *testing.T) {
			for _, version := range []string{"go1.2.4", "go1.2.3"} {
				marker := filepath.Join(t.TempDir(), "build")
				body := fmt.Sprintf(`#!/bin/sh
case "$GOCACHE" in /*/host-go-cache/build) ;; *) exit 1 ;; esac
test "$GOMODCACHE" = "${GOCACHE%%/build}/mod" || exit 2
if [ "$1" = version ]; then echo go version %s system/arch; else echo "$*" >> '%s'; fi
`, version, marker)
				if err := os.WriteFile(filepath.Join(bin, "go"), []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
				run, err := runEvidenceManagedWithSource(t, placement, "verification", "", true, func(root string) {
					runEvidenceWrite(t, root, ".weft/process.yaml", `process: {name: fixture}
initial: work
states: [{name: work}, {name: done, terminal: true, terminal_kind: success}]
transitions: [{from: work, to: [done]}]
verification: {go_test: [go, test], environment: {tools: {go: {exact: go1.2.3}}}}
`)
				})
				data, readErr := os.ReadFile(marker)
				if version == "go1.2.4" {
					if !os.IsNotExist(readErr) || run.complete.Success || len(run.result.Violations) != 1 || run.result.Violations[0].Type != "tool_version_mismatch" || len(run.result.Evidence) != 0 {
						t.Fatalf("launcher mismatch: %+v %v", run.result, err)
					}
					continue
				}
				if err != nil || !run.complete.Success || len(run.complete.GateResults) != 1 || string(data) != "build ./...\n" || len(run.evaluations) != 1 || !strings.Contains(run.evaluations[0].GateReason, "no_packages") {
					t.Fatalf("managed build %q %+v %v", data, run.result, err)
				}
				receipt, err := verification.DecodeReceipt(run.complete.GateResults[0].Evidence)
				if err != nil || receipt.Version != 2 || receipt.Environment.Plan != "go_test" || receipt.ResultRef != *run.complete.WorkspaceResultRef {
					t.Fatalf("receipt %+v %v", receipt, err)
				}
			}
		})
	}
}
