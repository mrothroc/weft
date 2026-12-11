//go:build unix

package runcomposition_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/codex"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestAdhocAdapterExecutionTimeoutOutcome(t *testing.T) {
	workflow := strings.Replace(executionTwoStates, "model: model-b,", "execution_timeout: 500ms, model: model-b,", 1)
	f := nativeComposition(t, workflow)
	// Live host observation made the old outcome load-dependent: retained probe
	// failures correctly require inspection, even after a successful join. A wall
	// deadline could also expire during launch preparation, passing this assertion
	// without testing drain at all. Fire the existing logical 500ms timeout source
	// from the resumed engine's initial census, then assert the post-reap census
	// was reached. Its injected answer selects known versus unproven drain without
	// a timing race. A discarded stale sampler result is not itself uncertainty.
	control := configureAdhocDeadlineAdapter(t, f, nil)
	out, err := runAdhocDeadline(t, f, control)
	var timeout *executor.ExecutionTimeoutError
	if !errors.As(err, &timeout) || timeout.Timeout != 500*time.Millisecond {
		t.Fatalf("effective stage timeout lost\n%s", adhocDeadlineDiagnostics(out, err))
	}
	outcome, code := dispatch.ClassifyOutcome(out, err)
	if outcome != "execution_timeout" || code != 5 {
		t.Fatalf("outcome=%s exit_code=%d\n%s", outcome, code, adhocDeadlineDiagnostics(out, err))
	}
	state := f.record(t, out.RunID)
	if len(state.StageVisits) != 2 {
		t.Fatalf("visits=%+v", state.StageVisits)
	}
	if state.StageVisits[0].Status != "complete" {
		t.Fatalf("author anchor not completed: %+v", state.StageVisits[0])
	}
	visit := state.StageVisits[1]
	if visit.Status != "aborted" || visit.Termination == nil || visit.Termination.Kind != executor.TerminalReportFail || visit.Termination.Reason != executor.ExecutionTimeoutReason || visit.Output.Digest != "" {
		t.Fatalf("timeout visit not retained accurately: status=%s termination=%+v output=%+v", visit.Status, visit.Termination, visit.Output)
	}
	if f.gates.calls != 0 {
		t.Fatalf("gate ran after timeout: %d", f.gates.calls)
	}
}

// TestAdhocExecutionTimeoutAfterCommitNamesRetainedCommit: an engine that
// commits and then outlives its stage execution_timeout must end as a handled
// execution_timeout that names the retained branch and head commit, so the
// operator can recover the work, not as an unexplained recovery_required.
func TestAdhocExecutionTimeoutAfterCommitNamesRetainedCommit(t *testing.T) {
	workflow := strings.Replace(executionTwoStates, "model: model-b,", "execution_timeout: 500ms, model: model-b,", 1)
	f := nativeComposition(t, workflow)
	// Like the pilot repository, the source has a configured remote, so the
	// external-effect observer has a destination to check after the limit.
	origin := filepath.Join(t.TempDir(), "origin.git")
	nativeCompositionGit(t, f.root, "init", "-q", "--bare", origin)
	nativeCompositionGit(t, f.root, "remote", "add", "origin", origin)
	nativeCompositionGit(t, f.root, "push", "-q", "origin", "HEAD:refs/heads/main")
	control := configureAdhocDeadlineAdapterWork(t, f, nil, `printf 'committed before the limit\n' > timed-out-work.txt
git add timed-out-work.txt >/dev/null
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm 'fixture: work committed before the limit' >/dev/null`)
	out, err := runAdhocDeadline(t, f, control)
	outcome, code := dispatch.ClassifyOutcome(out, err)
	if outcome != "execution_timeout" || code != 5 {
		t.Fatalf("outcome=%s exit_code=%d\n%s", outcome, code, adhocDeadlineDiagnostics(out, err))
	}
	if out.Result == nil || out.Result.RefName == "" || out.Result.HeadCommit == "" || out.Result.HeadCommit == out.Result.BaseCommit {
		t.Fatalf("timed-out run does not name the retained commit: result=%+v\n%s", out.Result, adhocDeadlineDiagnostics(out, err))
	}
	subject, gitErr := exec.CommandContext(t.Context(), "git", "-C", f.root, "log", "-1", "--format=%s", out.Result.HeadCommit).Output()
	if gitErr != nil || strings.TrimSpace(string(subject)) != "fixture: work committed before the limit" {
		t.Fatalf("retained head %s is not the engine's commit: %q %v", out.Result.HeadCommit, subject, gitErr)
	}
	// The operator's next step names the retained commit and how to recover.
	d := dispatch.DiagnoseAdhoc(out, err)
	if d == nil || d.ReasonCode != executor.ExecutionTimeoutReason || !strings.Contains(d.NextStep, out.Result.RefName) || !strings.Contains(d.NextStep, out.Result.HeadCommit) || !strings.Contains(d.NextStep, "execution_timeout") {
		t.Fatalf("timeout diagnostic does not name the retained commit and recovery step: %+v", d)
	}
}

func TestAdhocAdapterExecutionTimeoutUnprovenDrainOutcome(t *testing.T) {
	workflow := strings.Replace(executionTwoStates, "model: model-b,", "execution_timeout: 500ms, model: model-b,", 1)
	f := nativeComposition(t, workflow)
	censusErr := errors.New("fixture post-join census unavailable")
	control := configureAdhocDeadlineAdapter(t, f, censusErr)
	out, err := runAdhocDeadline(t, f, control)
	var timeout *executor.ExecutionTimeoutError
	if !errors.As(err, &timeout) || timeout.Timeout != 500*time.Millisecond {
		t.Fatalf("effective stage timeout lost\n%s", adhocDeadlineDiagnostics(out, err))
	}
	outcome, code := dispatch.ClassifyOutcome(out, err)
	if outcome != "infrastructure_error" || code != 2 {
		t.Fatalf("outcome=%s exit_code=%d\n%s", outcome, code, adhocDeadlineDiagnostics(out, err))
	}
	var failure *executor.ExecutionFailureError
	if !errors.As(err, &failure) || !failure.InspectionRequired || failure.Reason != executor.ExecutionTimeoutReason || !strings.Contains(failure.Message, "process evidence requires inspection") {
		t.Fatalf("unproven drain lost inspection diagnostic\n%s", adhocDeadlineDiagnostics(out, err))
	}
	var observation *execproc.ProcessObservationError
	if !errors.As(err, &observation) || observation.Reason != "PROCESS_DRAIN_UNCONFIRMED" || observation.Evidence == nil || !observation.Evidence.Joined || observation.Evidence.DrainKnown || !strings.Contains(observation.Evidence.Reason, censusErr.Error()) {
		t.Fatalf("injected census failure lost joined/unproven evidence\n%s", adhocDeadlineDiagnostics(out, err))
	}
	state := f.record(t, out.RunID)
	if len(state.StageVisits) != 2 || state.StageVisits[0].Status != "complete" {
		t.Fatalf("census failure affected author anchor: %+v", state.StageVisits)
	}
	if f.gates.calls != 0 {
		t.Fatalf("gate ran after timeout: %d", f.gates.calls)
	}
}

func TestAdhocAdapterExecutionTimeoutDuringLaunchCapture(t *testing.T) {
	workflow := strings.Replace(executionTwoStates, "model: model-b,", "execution_timeout: 500ms, model: model-b,", 1)
	f := nativeComposition(t, workflow)
	control := configureAdhocDeadlineAdapter(t, f, nil)
	control.duringCapture = true
	out, err := runAdhocDeadline(t, f, control)
	var timeout *executor.ExecutionTimeoutError
	if !errors.As(err, &timeout) || timeout.Timeout != 500*time.Millisecond {
		t.Fatalf("effective stage timeout lost\n%s", adhocDeadlineDiagnostics(out, err))
	}
	outcome, code := dispatch.ClassifyOutcome(out, err)
	if outcome != "infrastructure_error" || code != 2 {
		t.Fatalf("outcome=%s exit_code=%d\n%s", outcome, code, adhocDeadlineDiagnostics(out, err))
	}
	var failure *executor.ExecutionFailureError
	if !errors.As(err, &failure) || !failure.InspectionRequired || failure.Reason != executor.ExecutionTimeoutReason || !strings.Contains(failure.Message, "process evidence requires inspection") {
		t.Fatalf("capture timeout lost inspection diagnostic\n%s", adhocDeadlineDiagnostics(out, err))
	}
	var observation *execproc.ProcessObservationError
	if !errors.As(err, &observation) || observation.Reason != "PROCESS_DRAIN_UNCONFIRMED" || observation.Evidence == nil || !observation.Evidence.Joined || observation.Evidence.DrainKnown || observation.Evidence.Reason != "launch identity uncertain" || observation.InitialSample != nil || observation.PostJoinSample != nil {
		t.Fatalf("capture timeout did not retain uncertain-launch evidence\n%s", adhocDeadlineDiagnostics(out, err))
	}
	state := f.record(t, out.RunID)
	if len(state.StageVisits) != 2 || state.StageVisits[0].Status != "complete" {
		t.Fatalf("capture timeout affected author anchor: %+v", state.StageVisits)
	}
	if f.gates.calls != 0 {
		t.Fatalf("gate ran after timeout: %d", f.gates.calls)
	}
}

// Walk both ordinary wrappers and errors.Join branches: the safe outer message
// intentionally hides the raw cause. Issue keys/counts are retained in the
// evidence Reason; the internal issue map and callback-only finish facts are not
// exported on the error chain. JSON expands nested initial/post-join diagnostics.
func adhocDeadlineDiagnostics(out dispatch.DispatchOutcome, err error) string {
	var detail strings.Builder
	if out.Observation != nil {
		fmt.Fprintf(&detail, "terminal_kind=%s confirmed=%t\n", out.Observation.Terminal.Kind, out.Observation.Terminal.Confirmed)
	}
	var observation *execproc.ProcessObservationError
	if !errors.As(err, &observation) {
		detail.WriteString("process_observation=<absent> evidence_reason_with_issue_keys=<unavailable>\n")
	}
	var walk func(error, int)
	walk = func(cause error, depth int) {
		if cause == nil {
			return
		}
		fmt.Fprintf(&detail, "%s%T: %+v\n", strings.Repeat("  ", depth), cause, cause)
		if observation, ok := cause.(*execproc.ProcessObservationError); ok {
			fmt.Fprintf(&detail, "observation_reason=%q\n", observation.Reason)
			if observation.Evidence != nil {
				fmt.Fprintf(&detail, "evidence_reason_with_issue_keys=%q\n", observation.Evidence.Reason)
			}
			encoded, encodeErr := json.Marshal(map[string]any{"evidence": observation.Evidence, "initial_sample": observation.InitialSample, "post_join_sample": observation.PostJoinSample})
			fmt.Fprintf(&detail, "observation=%s marshal_error=%v\n", encoded, encodeErr)
		}
		if joined, ok := cause.(interface{ Unwrap() []error }); ok {
			for _, child := range joined.Unwrap() {
				walk(child, depth+1)
			}
		} else {
			walk(errors.Unwrap(cause), depth+1)
		}
	}
	walk(err, 0)
	return detail.String()
}

func configureAdhocDeadlineAdapter(t *testing.T, f *nativeCompositionFixture, afterExitErr error) *adhocDeadlineControl {
	t.Helper()
	return configureAdhocDeadlineAdapterWork(t, f, afterExitErr, "")
}

// configureAdhocDeadlineAdapterWork runs work (shell) in the resumed engine's
// workspace before it blocks past its execution_timeout.
func configureAdhocDeadlineAdapterWork(t *testing.T, f *nativeCompositionFixture, afterExitErr error, work string) *adhocDeadlineControl {
	t.Helper()
	control := &adhocDeadlineControl{expired: make(chan struct{}), wantFailure: afterExitErr != nil}
	if work != "" {
		// The logical deadline waits for the engine's work marker, so the
		// engine has finished that work when the limit expires.
		control.workDone = filepath.Join(t.TempDir(), "work-done")
		work += "\n: > \"$FIXTURE_DEADLINE_WORK_DONE\""
	}
	t.Setenv("FIXTURE_DEADLINE_WORK_DONE", control.workDone)
	binary := filepath.Join(t.TempDir(), "codex")
	release := filepath.Join(t.TempDir(), "release")
	if err := syscall.Mkfifo(release, 0600); err != nil {
		t.Fatal(err)
	}
	fifo, err := os.OpenFile(release, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fifo.Close() })
	t.Setenv("FIXTURE_DEADLINE_RELEASE", release)
	// A builtin read blocks indefinitely on an unreleased FIFO: one real leader,
	// no descendants, natural-exit timer or dependency on reaching sleep in time.
	// Warm-up keeps macOS's first-exec cost outside the execution attempt.
	executortest.WriteFakeEngine(t, binary, `#!/bin/sh
set -eu
while IFS= read -r line; do :; done
case "$*" in *resume*) `+work+`
IFS= read -r release < "$FIXTURE_DEADLINE_RELEASE";; esac
printf '%s\n' '{"type":"thread.started","thread_id":"author-session"}' '{"type":"turn.completed"}'
`)
	factory := codex.NewAdapterFactory(func(string) (string, error) { return binary, nil })
	f.deps.Registry.RegisterAdapter("codex", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		cfg.EnvAllowlist = []string{"PATH", "TMPDIR", "FIXTURE_DEADLINE_WORK_DONE", "FIXTURE_DEADLINE_RELEASE"}
		adapter, err := factory(cfg)
		if err != nil {
			return nil, err
		}
		probe := adhocDeadlineCensus{}
		if cfg.Model == "model-b" {
			if cfg.Invocation == nil || cfg.Invocation.Session == nil || cfg.Invocation.Session.Resume == nil {
				return nil, errors.New("deadline fixture requires beta to resume its author session")
			}
			probe.afterExitErr = afterExitErr
			probe.control = control
		}
		return adhocDeadlineAdapter{Executor: adapter, probe: probe}, nil
	})
	f.deps.BootConfig.ExecutionTimeout = 3 * time.Second
	return control
}

type adhocDeadlineControl struct {
	expired       chan struct{}
	workDone      string
	expire        sync.Once
	wantFailure   bool
	duringCapture bool
	timeouts      atomic.Int32
	captures      atomic.Int32
	captureExpiry atomic.Int32
	uncertain     atomic.Int32
	liveSamples   atomic.Int32
	absentSamples atomic.Int32
	failures      atomic.Int32
	graceArms     atomic.Int32
}

func (c *adhocDeadlineControl) graceSource(arm execproc.TimeoutArm) <-chan struct{} {
	fired := make(chan struct{})
	if arm.Owner != "term-grace" {
		return nil
	}
	if c.graceArms.Add(1) == 1 {
		close(fired)
		return fired
	}
	time.AfterFunc(10*time.Second, func() { close(fired) })
	return fired
}

func (c *adhocDeadlineControl) timeoutSource(timeout time.Duration) <-chan struct{} {
	if timeout == 500*time.Millisecond {
		c.timeouts.Add(1)
		return c.expired
	}
	return nil // The author turn completes normally; no wall timer chooses evidence.
}

// awaitWork holds the logical deadline until the engine's work marker exists.
func (c *adhocDeadlineControl) awaitWork(ctx context.Context) error {
	limit := time.Now().Add(30 * time.Second)
	for c.workDone != "" {
		if time.Now().After(limit) {
			return errors.New("deadline fixture: engine work marker never appeared")
		}
		if _, err := os.Stat(c.workDone); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return nil
}

func runAdhocDeadline(t *testing.T, f *nativeCompositionFixture, c *adhocDeadlineControl) (dispatch.DispatchOutcome, error) {
	t.Helper()
	ctx := execproc.WithTimeoutSource(t.Context(), c.timeoutSource)
	// The TERM grace is test-owned, never a wall-clock second: a loaded gate
	// host could miss the quiescence proof inside one real second and escalate
	// to a KILL. Its first arm releases at once, so every run takes the KILL
	// path; later arms bound the post-KILL quiescence proof behind a generous
	// backstop that a proof never waits for on a quiet group.
	ctx = execproc.OwnedTimeoutSourceContext(ctx, execproc.WithTimeoutSource(ctx, nil, c.graceSource), "term-grace")
	out, err := dispatch.NewService(f.deps).Dispatch(ctx, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Executor: "native"}})
	wantFailures := int32(0)
	if c.wantFailure {
		wantFailures = 1
	}
	if c.duringCapture {
		if c.timeouts.Load() != 1 || c.captures.Load() != 1 || c.captureExpiry.Load() != 1 || c.uncertain.Load() != 1 || c.liveSamples.Load() != 0 || c.absentSamples.Load() != 0 || c.failures.Load() != 0 {
			t.Fatalf("capture path not exercised: timers=%d captures=%d capture_expiry=%d uncertain_cleanup=%d live=%d post_reap=%d failures=%d\n%s", c.timeouts.Load(), c.captures.Load(), c.captureExpiry.Load(), c.uncertain.Load(), c.liveSamples.Load(), c.absentSamples.Load(), c.failures.Load(), adhocDeadlineDiagnostics(out, err))
		}
	} else if c.graceArms.Load() < 1 {
		t.Fatalf("termination did not arm the owned TERM grace\n%s", adhocDeadlineDiagnostics(out, err))
	} else if c.timeouts.Load() != 1 || c.captures.Load() != 1 || c.liveSamples.Load() < 1 || c.absentSamples.Load() != 1 || c.failures.Load() != wantFailures {
		t.Fatalf("deadline fixture did not exercise the selected drain path: timers=%d captures=%d live=%d post_reap=%d failures=%d want_failure=%t\n%s", c.timeouts.Load(), c.captures.Load(), c.liveSamples.Load(), c.absentSamples.Load(), c.failures.Load(), c.wantFailure, adhocDeadlineDiagnostics(out, err))
	}
	return out, err
}

type adhocDeadlineAdapter struct {
	iexecutor.Executor
	probe adhocDeadlineCensus
}

func (a adhocDeadlineAdapter) Execute(ctx context.Context, workspace string, quest *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	// The real adapter preserves an explicit probe and still owns execution,
	// TERM/KILL, join, observation delivery and timeout classification.
	return a.Executor.Execute(execproc.WithProcessIdentityProbe(ctx, a.probe), workspace, quest)
}

// A/B follow builtins_test.deadlineProbe: a one-row table with synthetic birth
// identity and positive kernel absence verification. Live/reused PIDs and probe
// errors cannot authorize absence. B injects an unavailable census after reap.
// C supplies a synthetic quiescent uncertain-cleanup table, which cannot grant a
// drain. None uses the native snapshot, sampler or engine identity lookup.
//
// Only the diagnostic census (CensusWithDiagnostics) is the initial sample or
// the post-join drain. That is where an absent leader is counted as the
// post-reap sample and where afterExitErr is injected. A plain Census is the
// 5ms periodic observation; finding the leader absent there is ordinary
// observation, so it returns an empty complete table without counting or
// injecting. Counting the periodic sample would add a second post-reap sample
// under load and defeat the exact-one assertion.
type adhocDeadlineCensus struct {
	afterExitErr error
	control      *adhocDeadlineControl
}

func (p adhocDeadlineCensus) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	if p.control != nil {
		p.control.captures.Add(1)
		if p.control.duringCapture {
			p.control.expire.Do(func() { close(p.control.expired) })
			<-ctx.Done()
			if errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
				p.control.captureExpiry.Add(1)
			}
			return execproc.ProcessIdentity{}, ctx.Err()
		}
	}
	return execproc.ProcessIdentity{PID: pid, ParentPID: os.Getpid(), Group: pid, Birth: "adhoc-deadline-fixture"}, nil
}

// Census is the periodic observation path. A leader that is already gone here
// is not the post-join drain census, so report an empty complete table without
// counting or injecting the configured failure.
func (p adhocDeadlineCensus) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	return p.census(ctx, false)
}

// CensusWithDiagnostics is the initial sample and the post-join drain. Only a
// diagnostic census that finds the leader absent is the post-reap sample: count
// it and inject afterExitErr.
func (p adhocDeadlineCensus) CensusWithDiagnostics(ctx context.Context, _ *execproc.CensusDiagnosticRecorder) ([]execproc.ProcessIdentity, error) {
	return p.census(ctx, true)
}

func (p adhocDeadlineCensus) census(ctx context.Context, diagnostic bool) ([]execproc.ProcessIdentity, error) {
	scope, ok := execproc.CensusScopeFromContext(ctx)
	if !ok || scope.Leader.PID <= 1 {
		return nil, errors.New("deadline fixture requires an owned census scope")
	}
	if p.control != nil && p.control.duringCapture {
		// Synthetic quiescent cleanup table: even with no live rows, an
		// uncertain launch cannot claim DrainKnown. The real wait still joins
		// the child; no post-reap census decides this case's inspection outcome.
		p.control.uncertain.Add(1)
		return nil, nil
	}
	if err := syscall.Kill(scope.Leader.PID, 0); err == syscall.ESRCH {
		if !diagnostic {
			fmt.Fprintf(os.Stderr, "PROBE-DIAG periodic-absent-ignored\n")
			return nil, nil
		}
		if p.control != nil {
			p.control.absentSamples.Add(1)
			if p.afterExitErr != nil {
				p.control.failures.Add(1)
			}
		}
		return nil, p.afterExitErr
	} else if err != nil {
		return nil, err
	}
	if p.control != nil {
		p.control.liveSamples.Add(1)
		if err := p.control.awaitWork(ctx); err != nil {
			return nil, err
		}
		p.control.expire.Do(func() { close(p.control.expired) })
	}
	return []execproc.ProcessIdentity{scope.Leader}, nil
}
