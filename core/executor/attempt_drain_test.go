package executor

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gate"
)

func TestAttemptDrainTimeoutRetainsExactCauseAndCheckpoint(t *testing.T) {
	f := newRunnerContractFixture(t)
	f.lease.Contract.ExecutionTimeout = time.Millisecond
	original := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New("secret-observation-canary")}
	f.engine.fn = func(ctx context.Context, _ TaskLease) (gate.StageOutput, error) {
		<-ctx.Done()
		return gate.StageOutput{}, original
	}
	err := f.runtime(false, nil).Run(t.Context())
	var timeout *ExecutionTimeoutError
	var observation *execproc.ProcessObservationError
	if !errors.Is(err, ErrExecutionTimeout) || !errors.As(err, &timeout) || !errors.As(err, &observation) || observation != original {
		t.Fatalf("typed causes lost: %v", err)
	}
	if strings.Contains(err.Error(), "secret-observation-canary") {
		t.Fatalf("unsafe rendering: %v", err)
	}
	f.trace.wantReports(t, "fail")
	f.evidence(t, true, true)
}

func TestAttemptDrainHistoryNeverOverwritesUnknown(t *testing.T) {
	ctx := WithAttemptDrain(t.Context())
	s := AttemptDrainFromContext(ctx)
	if err := s.Register(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	if err := s.Finished(ctx, execproc.ProcessEvidence{Nonce: "first", Joined: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(ctx, "second"); err != nil {
		t.Fatal(err)
	}
	if err := s.Finished(ctx, execproc.ProcessEvidence{Nonce: "second", Joined: true, DrainKnown: true}); err != nil {
		t.Fatal(err)
	}
	if !s.Unknown() {
		t.Fatal("clean later scope erased earlier unknown")
	}
}

func TestTerminalNoLaunchEvidenceRequiresNoInvocation(t *testing.T) {
	refusal := &ProgressReportError{Outcome: ProgressReportRefused, Err: errors.New("fixture refusal")}
	for _, arm := range []struct {
		name      string
		configure func(*AttemptDrain)
		afterPrep func(*AttemptDrain)
		prepared  bool
		explicit  bool
		held      bool
		positive  bool
		pending   bool
	}{
		{name: "untouched", positive: true},
		{name: "prepared_final_notification", prepared: true, positive: true},
		{name: "explicit_retention", prepared: true, explicit: true, positive: true},
		{name: "sticky_hold", prepared: true, held: true, positive: true},
		{name: "no_collector"},
		{name: "in_flight", configure: func(s *AttemptDrain) { s.invocation++ }},
		{name: "unobserved_error", configure: func(s *AttemptDrain) {
			_ = s.finishStart(t.Context(), gate.StageOutput{}, errors.New("unobserved"), AttemptTimeoutFact{})
		}},
		{name: "pending_scope", pending: true, configure: func(s *AttemptDrain) { _ = s.Register(t.Context(), "pending") }},
		{name: "late_registration", prepared: true, pending: true, afterPrep: func(s *AttemptDrain) { _ = s.Register(t.Context(), "pending") }},
		{name: "frozen_pending_scope", prepared: true, pending: true,
			configure: func(s *AttemptDrain) { _ = s.Register(t.Context(), "pending") },
			afterPrep: func(s *AttemptDrain) {
				_ = s.Finished(t.Context(), execproc.ProcessEvidence{Nonce: "pending", NotStarted: true, DrainKnown: true})
			}},
		{name: "observation_failure", configure: func(s *AttemptDrain) {
			s.record(&execproc.ProcessObservationError{Err: errors.New("observation unavailable")}, AttemptTimeoutFact{})
		}},
		{name: "timeout", configure: func(s *AttemptDrain) { s.record(nil, AttemptTimeoutFact{TimedOut: true}) }},
		{name: "start_cause", configure: func(s *AttemptDrain) { s.startCause = &execproc.StartFailureError{} }},
		{name: "start_result", configure: func(s *AttemptDrain) { s.startResult = &ExecutionFailureError{} }},
		{name: "strict_not_started", configure: func(s *AttemptDrain) {
			s.invocation++
			_ = s.Register(t.Context(), "never-started")
			_ = s.Finished(t.Context(), execproc.ProcessEvidence{Nonce: "never-started", NotStarted: true, DrainKnown: true})
		}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			fixture := newRunnerContractFixture(t)
			policy := ProcessDrainPolicy{HoldsUnknown: true, AcceptsNoEngineLaunch: true}
			ctx := WithAttemptDrain(context.WithValue(t.Context(), processPolicyKey{}, policy))
			f := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: fixture.lease, Source: fixture.source, Checkpoints: fixture.store})
			if arm.name == "no_collector" {
				f.processDrain = nil
			}
			if arm.configure != nil {
				arm.configure(f.processDrain)
			}
			f.config.Recovery.held = arm.held
			if arm.prepared {
				kind := TerminalReportComplete
				if arm.explicit {
					kind = TerminalReportFail
				}
				_, err := f.Prepare(ctx, Finalization{Payload: TerminalPayload{Kind: kind}, NotificationFailure: &TerminalNotificationFailure{ReasonPrefix: "PROGRESS_REPORT_"}, InspectionRequired: arm.explicit, RetainCheckpoint: arm.explicit})
				if err != nil {
					t.Fatal(err)
				}
			}
			if arm.afterPrep != nil {
				arm.afterPrep(f.processDrain)
			}
			if err := f.FinishRun(ctx, refusal); !errors.Is(err, refusal) || !f.Receipt().Confirmed || f.Receipt().Kind != TerminalReportFail {
				t.Fatalf("expected one acknowledged Fail with original refusal: %+v %v", f.Receipt(), err)
			}
			fixture.trace.wantReports(t, "fail")
			drain := f.prepared.Payload.ProcessDrain
			if drain == nil {
				t.Fatal("Fail lacked a drain annotation")
			}
			if got := drain.Reason == "no_engine_launch"; got != arm.positive {
				t.Fatalf("no-launch proof=%t want=%t: %+v", got, arm.positive, drain)
			}
			if arm.positive && (drain.State != "proven_drained" || drain.Evidence == nil || len(drain.Evidence) != 0) {
				t.Fatalf("invalid empty proof: %+v", drain)
			}
			if arm.name == "strict_not_started" && (drain.State != "proven_drained" || len(drain.Evidence) != 1 || !drain.Evidence[0].NotStarted) {
				t.Fatalf("existing strict proof was lost: %+v", drain)
			}
			if arm.pending && (drain.State != "unknown" || len(drain.Evidence) != 1 || drain.Evidence[0].Nonce != "pending" || drain.Evidence[0].DrainKnown) {
				t.Fatalf("pending scope lost its unknown hold: %+v", drain)
			}
			if arm.positive && (f.prepared.InspectionRequired != arm.explicit || f.prepared.RetainCheckpoint != arm.explicit || f.config.Recovery.held != arm.held) {
				t.Fatalf("wrong retention after refusal: %+v held=%t", f.prepared, f.config.Recovery.held)
			}
		})
	}
}

type attemptEffectEngine func(context.Context, *Workspace) (gate.StageOutput, error)

func (e attemptEffectEngine) Execute(ctx context.Context, _ TaskLease, ws *Workspace) (gate.StageOutput, error) {
	return e(ctx, ws)
}
func TestAttemptDrainExternalEffectWinnerKeepsTimeoutFact(t *testing.T) {
	lease, p, source, repo := newFlatManagedProbe(t)
	remote := filepath.Join(t.TempDir(), "remote.git")
	worktreeCharacterizationGit(t, repo, "init", "--bare", "-q", remote)
	worktreeCharacterizationGit(t, repo, "remote", "add", "origin", remote)
	fired := make(chan struct{})
	lease.Contract.ExecutionTimeout = time.Hour
	original := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: errors.New("effect-secret-canary")}
	engine := attemptEffectEngine(func(ctx context.Context, ws *Workspace) (gate.StageOutput, error) {
		managedCommit(t, ws.RootDir, "answer")
		worktreeCharacterizationGit(t, ws.RootDir, "push", "origin", "HEAD:refs/heads/forced")
		close(fired)
		<-ctx.Done()
		return gate.StageOutput{}, original
	})
	store := newMockCheckpointStore()
	store.checkpoints[lease.TaskID] = &GateCheckpoint{TaskID: lease.TaskID}
	runtime := NewRunnerRuntime(lease, p, engine, flatProbeGates{flatProbeAccept}, source)
	runtime.SetCheckpointStore(store)
	err := runtime.Run(withEffectFixtureGrant(execproc.WithTimeoutSource(t.Context(), func(time.Duration) <-chan struct{} { return fired }), lease))
	var violation *ExternalEffectViolationError
	var retained *execproc.ProcessObservationError
	var timeout *ExecutionTimeoutError
	if !errors.As(err, &violation) || !errors.As(err, &retained) || retained != original || errors.As(err, &timeout) || errors.Is(err, ErrExecutionTimeout) {
		t.Fatalf("effect precedence/causes changed: %v", err)
	}
	if source.escalations != 1 || source.fails != 0 || len(source.results) != 0 || p.cleanupCalls != 0 || store.checkpoints[lease.TaskID] == nil {
		t.Fatal("effect lost its sole report or retained recovery")
	}
	if strings.Contains(err.Error(), "effect-secret-canary") || !strings.Contains(err.Error(), "coincident_attempt_timeout=true") {
		t.Fatalf("unsafe/missing timeout fact: %v", err)
	}
}

func TestProcessDrainFrozenAcrossTerminalJSONAndLateObservation(t *testing.T) {
	f := newRunnerContractFixture(t)
	ctx := WithAttemptDrain(t.Context())
	scope := AttemptDrainFromContext(ctx)
	if err := scope.Register(ctx, "launch"); err != nil {
		t.Fatal(err)
	}
	finalizer := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: f.lease, Source: f.source, Checkpoints: f.store})
	request := Finalization{Payload: TerminalPayload{Kind: TerminalReportFail, Reason: ExecutionTimeoutReason}}
	report, err := finalizer.Prepare(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	before := ProcessDrainEvidenceFromContext(report)
	if before.State != "unknown" {
		t.Fatal("missing pending launch")
	}
	raw, err := json.Marshal(finalizer.prepared.Payload)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "ProcessDrain") || strings.Contains(string(raw), "process_drain") {
		t.Fatalf("private annotation changed terminal JSON: %s", raw)
	}
	if err := scope.Finished(ctx, execproc.ProcessEvidence{Nonce: "launch", NotStarted: true, DrainKnown: true}); err != nil {
		t.Fatal(err)
	}
	frozen := ProcessDrainEvidenceFromContext(report)
	if frozen.State != "unknown" || !SameDrainEvidence(&before, &frozen) {
		t.Fatal("late observation changed selected evidence")
	}
	if err := finalizer.Finalize(ctx, request); err != nil {
		t.Fatal(err)
	}
	f.trace.wantReports(t, "fail")
}
func TestProcessDrainRetainsErrorOnlyEvidence(t *testing.T) {
	s := AttemptDrainFromContext(WithAttemptDrain(t.Context()))
	evidence := execproc.ProcessEvidence{Nonce: "unconfirmed", Leader: execproc.ProcessIdentity{PID: 44, Birth: "birth"}, Owned: []execproc.ProcessIdentity{{PID: 45, Birth: "child"}}}
	original := &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Evidence: &evidence, Err: errors.New("secret-private-cause")}
	s.record(original, AttemptTimeoutFact{})
	snapshot := s.Snapshot()
	if snapshot.State != "unknown" || len(snapshot.Evidence) != 1 || snapshot.Evidence[0].Owned[0].PID != 45 {
		t.Fatal("error-only process evidence was discarded")
	}
	evidence.Owned[0].PID = 99
	if snapshot.Evidence[0].Owned[0].PID != 45 || strings.Contains(snapshot.Reason, "secret") {
		t.Fatal("snapshot aliases cause or renders secrets")
	}
}

func TestNilAttemptDrainQueries(t *testing.T) {
	var drain *AttemptDrain
	t.Run("snapshot", func(t *testing.T) {
		if d := drain.Snapshot(); d.State != "unknown" || d.Reason != "unavailable" || d.Evidence == nil {
			t.Fatalf("nil snapshot=%+v", d)
		}
	})
	t.Run("activity", func(t *testing.T) {
		if drain.terminalSnapshot().active {
			t.Fatal("nil drain has activity")
		}
	})
	t.Run("unknown", func(t *testing.T) {
		if !drain.Unknown() {
			t.Fatal("nil drain claimed known")
		}
	})
}
