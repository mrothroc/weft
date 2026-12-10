//go:build unix

package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/testutil/gitfixture"
)

type tmpdirHoldProbe struct {
	*tmpdirCompletionReporter
	hold func(context.Context, executor.LeaseRef, string, string) error
}

func (p tmpdirHoldProbe) HoldWorkspaceRecovery(ctx context.Context, ref executor.LeaseRef, reason, locator string) error {
	return p.hold(ctx, ref, reason, locator)
}

func TestTmpdirRecoveryHoldRetryPreservesRunOutcome(t *testing.T) {
	for _, tc := range []struct {
		name      string
		firstErr  error
		wantCalls int
		wantError bool
	}{
		{"transient", errors.New("transport interrupted"), 2, false},
		{"refused", daemonproto.Error(daemonproto.CodeInvalidParams, "report refused"), 1, true},
		{"lease_lost", &executor.LeaseLostError{Loss: executor.LeaseLoss{Reason: executor.LeaseLossExpired}}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTmpdirCompletionFixture(t, false, false)
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			calls := 0
			f.authority = tmpdirHoldProbe{f.reporter, func(ctx context.Context, ref executor.LeaseRef, reason, locator string) error {
				calls++
				binding, ok := executor.LeaseBindingFromContext(ctx)
				deadline, bounded := ctx.Deadline()
				if !ok || binding.Lease != ref || ref != f.lease.Run.Lease || !bounded || !deadline.After(time.Now()) || ctx.Err() != nil {
					t.Fatalf("hold did not carry live lease authority: binding=%+v deadline=%s err=%v", binding, deadline, ctx.Err())
				}
				if reason != "tmpdir_uncovered_changes" || locator != filepath.Dir(f.root) {
					t.Fatalf("hold reason=%q locator=%q, want retained allocation for %q", reason, locator, f.root)
				}
				if _, err := os.Stat(filepath.Join(locator, ".weft-tmpdir-v1")); err != nil {
					t.Fatalf("hold locator does not contain the provenance marker: %v", err)
				}
				if calls == 1 {
					return tc.firstErr
				}
				return nil
			}}
			err := f.run(t, func(root string) { writeTmpdirChange(t, root, "new.txt") })
			f.assertHeld(t, err, "new.txt")
			if calls != tc.wantCalls || errors.Is(err, tc.firstErr) {
				t.Fatalf("hold called %d times, want %d, run outcome=%v", calls, tc.wantCalls, err)
			}
			logged := logs.String()
			if strings.Contains(logged, "level=ERROR") != tc.wantError ||
				(!tc.wantError && !strings.Contains(logged, "workspace recovery hold attempt unconfirmed")) {
				t.Fatalf("unexpected hold diagnostics:\n%s", logged)
			}
		})
	}
}

const tmpdirNoWorkspaceResult = "no_workspace_result"

func TestTmpdirDirtyWorkspaceBlocksComplete(t *testing.T) {
	for _, workflow := range []bool{true, false} {
		runner := "flat"
		if workflow {
			runner = "workflow"
		}
		t.Run(runner, func(t *testing.T) {
			for _, tc := range []struct {
				name, path string
				clone      bool
				gitAction  string
			}{
				{name: "clone/committed", path: "answer.txt", clone: true, gitAction: "commit"},
				{name: "clone/staged", path: "answer.txt", clone: true, gitAction: "stage"},
				{name: "clone/unstaged", path: "answer.txt", clone: true},
				{name: "clone/untracked", path: "new.txt", clone: true},
				{name: "clone/ignored", path: "ignored.txt", clone: true},
				{name: "empty/visible", path: "new.txt"},
				{name: "empty/hidden", path: ".new"},
				{name: "empty/git", path: ".git"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					f := newTmpdirCompletionFixture(t, workflow, tc.clone)
					err := f.run(t, func(root string) {
						if tc.path == ".git" {
							gitfixture.Init(t, root, gitfixture.InitOptions{Message: "new repository"})
							return
						}
						writeTmpdirChange(t, root, tc.path)
						if tc.gitAction != "" {
							trustGit(t, root, "add", "--", tc.path)
						}
						if tc.gitAction == "commit" {
							trustCommit(t, root, "engine result")
						}
					})
					f.assertHeld(t, err, tc.path)
				})
			}
		})
	}
}

func TestTmpdirCleanCompletionDeclaresAbsence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		workflow bool
		clone    bool
	}{
		{name: "workflow/clone", workflow: true, clone: true},
		{name: "workflow/empty", workflow: true},
		{name: "flat/clone", clone: true},
		{name: "flat/empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTmpdirCompletionFixture(t, tc.workflow, tc.clone)
			f.assertCleanComplete(t, f.run(t, nil))
		})
	}
}

func TestTmpdirPatchEvidenceWithChangesIsRetained(t *testing.T) {
	t.Run("committed", func(t *testing.T) {
		f := newTmpdirCompletionFixture(t, true, true)
		f.lease.Contract.CompletionContract = "patch_evidence"
		err := f.run(t, func(root string) {
			writeTmpdirChange(t, root, "answer.txt")
			trustGit(t, root, "add", "--", "answer.txt")
			trustCommit(t, root, "engine result")
		})
		f.assertHeld(t, err, "answer.txt")
	})
	t.Run("clean", func(t *testing.T) {
		f := newTmpdirCompletionFixture(t, true, true)
		f.lease.Contract.CompletionContract = "patch_evidence"
		f.assertCleanComplete(t, f.run(t, nil))
	})
}

func TestExternalTmpdirModeKeepsCompleteWrapper(t *testing.T) {
	f := newTmpdirCompletionFixture(t, true, false)
	f.lease.Contract.CompletionContract = "patch_evidence"
	f.provisioner = guardTestProvisioner{ws: &executor.Workspace{ID: "external-workspace", RootDir: t.TempDir(), Mode: executor.ModeTmpdir}}
	const artifact = `{"type":"patch","outcome":"patch_uploaded","uri":"fixture://patch"}`
	f.reporter.enrichComplete = func(result *executor.RunResult) {
		if len(result.Artifacts) != 0 {
			t.Errorf("runner supplied artifacts before the wrapper: %v", result.Artifacts)
		}
		result.Artifacts = append(result.Artifacts, artifact)
	}
	err := f.run(t, func(root string) { writeTmpdirChange(t, root, "answer.txt") })
	if err != nil || len(f.reporter.results) != 1 || f.reporter.failReason != "" || f.reporter.escalation != nil {
		t.Fatalf("external tmpdir wrapper did not complete normally: err=%v trace=%v", err, f.reporter.trace.snapshot())
	}
	if result := f.reporter.results[0]; !result.Success || !slices.Equal(result.Artifacts, []string{artifact}) {
		t.Fatalf("successful Complete with the wrapper artifact not delivered: success=%t artifacts=%v", result.Success, result.Artifacts)
	}
}

type tmpdirCompletionFixture struct {
	lease       executor.TaskLease
	authority   TaskLeaser
	provisioner executor.Provisioner
	reporter    *tmpdirCompletionReporter
	store       *resumeMockCheckpointStore
	sink        *runOnceSinkSpy
	root        string
}

type tmpdirCompletionReporter struct {
	*poolEffectBackend
	enrichComplete func(*executor.RunResult)
	rootAtComplete error
	root           *string
}

func (r *tmpdirCompletionReporter) Complete(ctx context.Context, token string, result executor.RunResult) error {
	_, r.rootAtComplete = os.Stat(*r.root)
	if r.enrichComplete != nil {
		r.enrichComplete(&result)
	}
	return r.poolEffectBackend.Complete(ctx, token, result)
}

func isolateTmpdirCompletionTest(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "0")
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_CONFIG", "GIT_CONFIG_PARAMETERS"} {
		if _, set := os.LookupEnv(name); set {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	tmp, err := os.MkdirTemp(t.TempDir(), "private-")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	t.Setenv("WEFT_RUNTIME_DIR", tmp)
}

func newTmpdirCompletionFixture(t *testing.T, workflow, clone bool) *tmpdirCompletionFixture {
	t.Helper()
	isolateTmpdirCompletionTest(t)
	lease := rrLease("tmpdir-result-task", "tmpdir-result-token")
	lease.RequiredEngine = "fixture"
	lease.LeaseTimeout = 5 * time.Minute
	lease.Contract.GateNames = nil
	if workflow {
		lease.Workflow = &executor.WorkflowSpec{ProcessYAML: trustWorkflow}
	}
	if clone {
		repo := t.TempDir()
		gitfixture.Init(t, repo, gitfixture.InitOptions{
			Message: "source baseline",
			Files:   map[string]string{"answer.txt": "base\n", ".gitignore": "ignored.txt\n"},
		})
		lease.Contract.RepoURL = repo
	}
	f := &tmpdirCompletionFixture{lease: lease, provisioner: executor.NewTmpdirProvisioner(), store: newResumeMockCheckpointStore()}
	f.reporter = &tmpdirCompletionReporter{poolEffectBackend: &poolEffectBackend{}, root: &f.root}
	f.authority = f.reporter
	return f
}

func writeTmpdirChange(t *testing.T, root, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), []byte("changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *tmpdirCompletionFixture) run(t *testing.T, change func(string)) error {
	t.Helper()
	engine := workerRuntimeEngineFunc(func(_ context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
		f.root = ws.RootDir
		if change != nil {
			change(f.root)
		}
		// Seed recovery material even in a gateless workflow, which has no gate
		// checkpoint of its own. A result refusal must preserve what was saved.
		f.store.add(executor.GateCheckpoint{
			CommandID: "tmpdir-test-checkpoint", TaskID: lease.TaskID, ExecutionID: lease.ExecutionID,
			LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, WorkspacePath: f.root,
		})
		return gate.StageOutput{}, nil
	})
	gates := approvingGates()
	runner := NewRunOnceExecutor(RunOnceConfig{
		Workflow: NewWorkflowRunner(f.reporter, nil, f.provisioner, gates),
		Reporter: f.reporter, Provisioner: f.provisioner, Checkpoints: f.store, Gates: gates,
		EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil },
		WrapSink: func(base executor.EventSink) executor.EventSink {
			f.sink = &runOnceSinkSpy{base: base}
			return f.sink
		},
	})
	_, err := runner.RunOnce(t.Context(), RunInput{
		Lease: f.lease, Authority: f.authority, RenewalCadence: 30 * time.Second, NextSequence: 1, ResultExpectation: "observational",
	})
	if f.root == "" {
		t.Fatalf("fake engine never entered the workspace: %v", err)
	}
	return err
}

func (f *tmpdirCompletionFixture) assertHeld(t *testing.T, err error, changedPath string) {
	t.Helper()
	var recovery *executor.WorkspaceResultRecoveryError
	if !errors.As(err, &recovery) || recovery.RootDir != f.root || recovery.Allocation != filepath.Dir(f.root) || !errors.Is(recovery, executor.ErrTmpdirWorkspaceResultUncovered) {
		t.Errorf("want tmpdir WorkspaceResultRecoveryError for %q with uncovered changes, got %v", f.root, err)
	}
	trace := f.reporter.trace.snapshot()
	if slices.Contains(trace, "complete") || slices.Contains(trace, "fail") || slices.Contains(trace, "escalate") || slices.Contains(trace, "state:delivered") {
		t.Errorf("uncovered changes admitted a terminal report or success entry: %v", trace)
	}
	if changedPath == ".git" {
		if info, statErr := os.Stat(filepath.Join(f.root, changedPath)); statErr != nil || !info.IsDir() {
			t.Errorf("new Git directory lost from %q: %v", f.root, statErr)
		}
	} else if data, readErr := os.ReadFile(filepath.Join(f.root, changedPath)); readErr != nil || string(data) != "changed\n" {
		t.Errorf("uncovered change lost from %q: content=%q err=%v", f.root, data, readErr)
	}
	cp, loadErr := f.store.LoadCheckpoint(t.Context(), f.lease.TaskID)
	if loadErr != nil || cp.WorkspacePath != f.root || f.store.deleteCount != 0 {
		t.Errorf("recovery checkpoint was not retained: checkpoint=%+v err=%v deletions=%d", cp, loadErr, f.store.deleteCount)
	}
}

func (f *tmpdirCompletionFixture) assertCleanComplete(t *testing.T, err error) {
	t.Helper()
	trace := f.reporter.trace.snapshot()
	if err != nil || len(f.reporter.results) != 1 || slices.Contains(trace, "fail") || slices.Contains(trace, "escalate") {
		t.Fatalf("want one confirmed clean Complete: err=%v trace=%v", err, trace)
	}
	result := f.reporter.results[0]
	if !result.Success || result.WorkspaceResultRef != nil || result.Completion == nil || result.Completion.ResultAbsenceReason != tmpdirNoWorkspaceResult {
		t.Errorf("clean Complete lacks explicit no_workspace_result: %+v", result.Completion)
	}
	terminalEvents := 0
	for _, event := range f.sink.snapshot() {
		if event.Kind != "terminal_outcome" {
			continue
		}
		terminalEvents++
		var payload struct {
			ResultReference     json.RawMessage `json:"result_reference"`
			ResultAbsenceReason string          `json:"result_absence_reason"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		if string(payload.ResultReference) != "null" || payload.ResultAbsenceReason != tmpdirNoWorkspaceResult {
			t.Errorf("clean terminal event lacks explicit absence: %s", event.Payload)
		}
	}
	if terminalEvents != 1 {
		t.Errorf("want one terminal event, got %d", terminalEvents)
	}
	if f.reporter.rootAtComplete != nil {
		t.Errorf("workspace was unavailable before Complete acknowledged: %v", f.reporter.rootAtComplete)
	}
	if _, err := os.Stat(f.root); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workspace was not removed after Complete acknowledged: %v", err)
	}
}
