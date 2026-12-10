package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

type adr0022RunStates struct {
	context executor.RunStateContext
	state   executor.RunState
	applied []executor.RunStateMutation
}

func (s *adr0022RunStates) ExecutionContext(context.Context) (executor.RunStateContext, error) {
	return s.context, nil
}
func (s *adr0022RunStates) Load(context.Context, string) (executor.RunState, error) {
	return s.state, nil
}
func (s *adr0022RunStates) Apply(_ context.Context, revision uint64, mutation executor.RunStateMutation) (executor.RunStateReceipt, error) {
	s.applied = append(s.applied, mutation)
	return executor.RunStateReceipt{RunID: s.state.RunID, Revision: revision + 1}, nil
}
func (s *adr0022RunStates) Lookup(context.Context, executor.ScopeTask) ([]executor.RunState, error) {
	return nil, errors.New("lookup not expected")
}
func (s *adr0022RunStates) Import(context.Context, executor.ImportRequest) (executor.RunStateReceipt, error) {
	return executor.RunStateReceipt{}, errors.New("import not expected")
}

var errADR0022EngineReached = errors.New("fixture: the engine factory was reached")

// adr0022Resolve resolves one stage against a recorded run state. The engine
// factory fails with a sentinel, so a stage that passes every continuity check
// returns that sentinel and a refused stage never reaches the factory at all.
// It asserts the typed refusal only, never the settings the runner resolved.
func adr0022Resolve(t *testing.T, sessions map[string]executor.AffinitySession, settings *process.ExecutionSettings) (engines []string, states *adr0022RunStates, err error) {
	t.Helper()
	run := executor.RunBinding{RunID: "run", Attempt: 1, Placement: "adhoc", DispatchedAt: time.Now().UTC(), Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}
	base := &executor.TaskLease{TaskID: "task", ExecutionID: "execution", Run: run, RequiredEngine: "native", Contract: executor.TaskContract{ExecutorDefaults: executor.ExecutionSettingsSnapshot{
		"native":  {Adapter: "codex", Model: "model"},
		"native2": {Adapter: "codex", Model: "model"},
		"native3": {Adapter: "pi", Model: "model"},
		"plain":   {Adapter: "claude", Model: "model"},
	}}}
	states = &adr0022RunStates{
		context: executor.RunStateContext{ScopeID: "scope", Subject: executor.RunStateSubject{Owner: "owner", Store: "store", TaskRef: "task"}, AuthorRef: "author", ExecutionID: "execution", Run: run, SessionDirectory: t.TempDir()},
		state:   executor.RunState{SchemaVersion: 1, RunID: "run", Revision: 1, AffinitySessions: sessions},
	}
	for anchor := range sessions {
		states.state.StageVisits = append(states.state.StageVisits, executor.RunStateVisit{Stage: anchor, Status: "complete"})
	}
	runner := &WorkflowRunner{runStates: states, stageBaseline: base, stateStarted: true, engineFactory: func(name string) (executor.RuntimeEngine, error) {
		engines = append(engines, name)
		return nil, errADR0022EngineReached
	}}
	def := &process.ProcessDefinition{States: map[string]process.State{"beta": {Name: "beta", ExecutorAction: "compose", Execution: settings}}}
	lease := *base
	_, _, _, _, err = runner.resolveStage(t.Context(), &lease, &executor.Workspace{RootDir: t.TempDir()}, def, "beta")
	return engines, states, err
}

func adr0022WantRefusal(t *testing.T, engines []string, states *adr0022RunStates, err error, reason string) {
	t.Helper()
	var continuity *executor.SessionContinuityError
	if !errors.As(err, &continuity) || continuity.Reason != reason {
		t.Fatalf("want %s, got %T %v", reason, err, err)
	}
	if len(engines) != 0 || len(states.applied) != 0 {
		t.Fatalf("a refused stage reached an effect: engines=%v run-state mutations=%+v", engines, states.applied)
	}
}

func adr0022WantAdmitted(t *testing.T, engines []string, err error, engine string) {
	t.Helper()
	if !errors.Is(err, errADR0022EngineReached) || len(engines) != 1 || engines[0] != engine {
		t.Fatalf("want the stage admitted to engine %q, got err=%v engines=%v", engine, err, engines)
	}
}

// TestADR0022RequiredResumeNeedsNativeSession pins section 2: a stage that
// declares session continuity (an affinity anchor, here both a fresh
// self-anchor and a recorded one) is refused SESSION_RESUME_UNAVAILABLE when
// its engine's adapter has no native session support. It is never run as a
// fresh, unanchored invocation instead.
func TestADR0022RequiredResumeNeedsNativeSession(t *testing.T) {
	recorded := map[string]executor.AffinitySession{"alpha": {Engine: "plain", SessionID: "author-session"}}
	t.Run("recorded anchor on a non-native engine", func(t *testing.T) {
		engines, states, err := adr0022Resolve(t, recorded, &process.ExecutionSettings{Engine: "plain", SessionAffinity: "alpha"})
		adr0022WantRefusal(t, engines, states, err, "SESSION_RESUME_UNAVAILABLE")
	})
	t.Run("fresh self-anchor on a non-native engine", func(t *testing.T) {
		engines, states, err := adr0022Resolve(t, nil, &process.ExecutionSettings{Engine: "plain", SessionAffinity: "beta"})
		adr0022WantRefusal(t, engines, states, err, "SESSION_RESUME_UNAVAILABLE")
	})
	t.Run("control: a non-native engine with no continuity is admitted", func(t *testing.T) {
		engines, _, err := adr0022Resolve(t, nil, &process.ExecutionSettings{Engine: "plain"})
		adr0022WantAdmitted(t, engines, err, "plain")
	})
	t.Run("control: the same anchor on a native engine is admitted", func(t *testing.T) {
		native := map[string]executor.AffinitySession{"alpha": {Engine: "native", SessionID: "author-session"}}
		engines, _, err := adr0022Resolve(t, native, &process.ExecutionSettings{Engine: "native", SessionAffinity: "alpha"})
		adr0022WantAdmitted(t, engines, err, "native")
	})
}

// TestADR0022EngineChangeWithinAffinityRefused pins section 6: a stage that
// continues an anchor's session on a different engine than the one that
// recorded it is refused SESSION_CONTEXT_TRANSFER_UNAVAILABLE, whether the
// other engine shares the adapter or not.
func TestADR0022EngineChangeWithinAffinityRefused(t *testing.T) {
	recorded := map[string]executor.AffinitySession{"alpha": {Engine: "native", SessionID: "author-session"}}
	for _, engine := range []string{"native2", "native3", "plain"} {
		t.Run("recorded on native, continued on "+engine, func(t *testing.T) {
			engines, states, err := adr0022Resolve(t, recorded, &process.ExecutionSettings{Engine: engine, SessionAffinity: "alpha"})
			adr0022WantRefusal(t, engines, states, err, "SESSION_CONTEXT_TRANSFER_UNAVAILABLE")
		})
	}
	t.Run("control: the recording engine is admitted", func(t *testing.T) {
		engines, _, err := adr0022Resolve(t, recorded, &process.ExecutionSettings{Engine: "native", SessionAffinity: "alpha"})
		adr0022WantAdmitted(t, engines, err, "native")
	})
	t.Run("control: another engine without the affinity is admitted", func(t *testing.T) {
		engines, _, err := adr0022Resolve(t, recorded, &process.ExecutionSettings{Engine: "native2"})
		adr0022WantAdmitted(t, engines, err, "native2")
	})
}
