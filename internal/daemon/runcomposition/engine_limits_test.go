//go:build unix

package runcomposition_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

// limitsWorkflow is a gate-free two-stage workflow: it reaches the engine twice
// without needing a rejecting gate to force a revision.
const limitsWorkflow = `process: {name: opaque}
initial: alpha
states:
 - {name: alpha, executor_action: compose}
 - {name: beta, executor_action: apply}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
`

// revisionRoundsWorkflow declares a stage-level max_revision_rounds, so a
// workflow lease built from it can park before the lease-wide budget runs out.
// The definition is valid for core/process (the setting requires declared
// outputs and an artifact hook); runcomposition itself never parses it.
const revisionRoundsWorkflow = `process: {name: revision-rounds-fixture}
initial: alpha
states:
 - name: alpha
   executor_action: compose
   execution: {max_revision_rounds: 1}
   outputs:
    - {name: draft, path: .weft/artifacts/draft.md}
   artifact_hook: {version: 1, handler: opaque}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [omega]}
`

// limitsRound is one adapter invocation as the engine saw it: the quest's
// runner-populated limits, the deadline actually on the context, and the block
// the prompt renderer would produce.
type limitsRound struct {
	deadline    time.Time
	hasDeadline bool
	limits      iexecutor.RunLimits
	revision    bool
	rendered    string
}

type limitsCapture struct {
	mu     sync.Mutex
	rounds []limitsRound
}

func (c *limitsCapture) record(ctx context.Context, quest *iexecutor.Quest) {
	deadline, ok := ctx.Deadline()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rounds = append(c.rounds, limitsRound{deadline: deadline, hasDeadline: ok, limits: quest.Limits, revision: quest.Revision != nil, rendered: cliexec.RenderLimitsData(quest)})
}

func (c *limitsCapture) snapshot() []limitsRound {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]limitsRound(nil), c.rounds...)
}

// limitsAdapter is the in-process engine the pool and spoof tests reach. It
// records the quest runcomposition handed it and completes without spawning a
// CLI, so the test never depends on an installed agent binary.
type limitsAdapter struct{ capture *limitsCapture }

func (a limitsAdapter) Execute(ctx context.Context, _ string, quest *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	a.capture.record(ctx, quest)
	events := make(chan iexecutor.Event, 1)
	events <- iexecutor.CompleteEvent{}
	close(events)
	return events, nil
}

// limitsSessionAdapter adds a native session so the affinity workflow can
// resume its second stage; executionTwoStates declares that affinity.
type limitsSessionAdapter struct {
	capture *limitsCapture
	cfg     iexecutor.ExecutorConfig
}

func (a limitsSessionAdapter) Execute(ctx context.Context, _ string, quest *iexecutor.Quest) (<-chan iexecutor.Event, error) {
	a.capture.record(ctx, quest)
	session := executor.AffinitySession{Engine: a.cfg.Name, AdapterVersion: "codex-json-v1", SessionID: "limits-session", Model: a.cfg.Model}
	if request := a.cfg.Invocation.Session; request != nil {
		session.Principal = request.Principal
		session.PortabilityScope = request.PortabilityScope
	}
	events := make(chan iexecutor.Event, 2)
	events <- iexecutor.NativeSessionEvent{Session: session}
	events <- iexecutor.CompleteEvent{}
	close(events)
	return events, nil
}

func limitsRegistry(t *testing.T, capture *limitsCapture) *iexecutor.ExecutorRegistry {
	t.Helper()
	registry := iexecutor.NewExecutorRegistry()
	registry.RegisterAdapter("codex", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return limitsAdapter{capture: capture}, nil
	})
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "native", Adapter: "codex", Model: "fixture", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	return registry
}

// TestPoolEnginePromptCarriesRunnerLimits is the pool placement: the runner
// arms the attempt deadline and injects the revision, and the adapter must see
// them on the quest. The short parent context wins over the one-hour configured
// cap, so this is also AC3: the rendered value follows ctx.Deadline(), never a
// second computation of the configured timeout.
func TestPoolEnginePromptCarriesRunnerLimits(t *testing.T) {
	capture := &limitsCapture{}
	registry := limitsRegistry(t, capture)
	factory := runcomposition.EngineFactoryFromRegistry(registry)
	source := &executionSource{}
	provisioner := &executionProvisioner{root: t.TempDir()}
	runner := (runcomposition.Capabilities{Prompts: worker.DefaultPromptContextExtractor()}).Workflow(source, factory, provisioner)
	// The "limits" key is a spoof: Quest.Limits is json:"-", so it must not win.
	lease := executor.TaskLease{
		Run:            executor.RunBinding{Placement: "pool"},
		TaskID:         "fixture",
		LeaseToken:     "fixture",
		RequiredEngine: "native",
		TaskSpec:       []byte(`{"task":{"id":"fixture","description":"fixture prompt"},"revision":{"attempt":1,"gate_name":"inspect"},"limits":{"deadline":"1999-01-01T00:00:00Z","revision_used":99,"revision_limit":99}}`),
		Workflow:       &executor.WorkflowSpec{ProcessYAML: limitsWorkflow, StartState: "alpha", TargetState: "omega"},
	}
	lease.Contract.RevisionBudget = 3
	lease.Contract.ExecutionTimeout = time.Hour

	parent, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	if err := runner.RunWorkflow(parent, &lease); err != nil {
		t.Fatal(err)
	}

	rounds := capture.snapshot()
	if len(rounds) == 0 {
		t.Fatal("pool workflow reached no engine")
	}
	got := rounds[0]
	if !got.hasDeadline {
		t.Fatal("pool runner armed no attempt deadline")
	}
	if !got.limits.Deadline.Equal(got.deadline) {
		t.Fatalf("pool limits deadline %v is not the runner's ctx deadline %v", got.limits.Deadline, got.deadline)
	}
	if got.limits.Deadline.After(time.Now().Add(5 * time.Minute)) {
		t.Fatalf("pool deadline came from the configured cap, not the short ctx: %v", got.limits.Deadline)
	}
	if !got.revision || got.limits.RevisionUsed != 1 || got.limits.RevisionLimit != 3 {
		t.Fatalf("pool revision limits = %+v (revision=%t)", got.limits, got.revision)
	}
}

// TestAdhocEnginePromptCarriesRunnerLimits is the ad hoc placement. It resumes
// a second stage, so both rounds prove the composition carries the runner's own
// context deadline and a fresh per-attempt cap after the resume.
func TestAdhocEnginePromptCarriesRunnerLimits(t *testing.T) {
	f := nativeComposition(t, executionTwoStates)
	capture := &limitsCapture{}
	f.deps.Registry.RegisterAdapter("codex", func(cfg iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return limitsSessionAdapter{capture: capture, cfg: cfg}, nil
	})
	f.deps.BootConfig.ExecutionTimeout = time.Hour

	parent, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	out, err := dispatch.NewService(f.deps).Dispatch(parent, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque fixture", Executor: "native"}})
	if err != nil {
		t.Fatal(err)
	}
	_ = out

	rounds := capture.snapshot()
	if len(rounds) < 2 {
		t.Fatalf("ad hoc workflow reached %d attempts, want a resumed second", len(rounds))
	}
	for i, round := range rounds[:2] {
		if !round.hasDeadline {
			t.Fatalf("ad hoc attempt %d armed no deadline", i)
		}
		if !round.limits.Deadline.Equal(round.deadline) {
			t.Fatalf("ad hoc attempt %d limits deadline %v is not the runner's ctx deadline %v", i, round.limits.Deadline, round.deadline)
		}
	}
	// The resumed attempt is not charged the first attempt's remaining cap: the
	// runner arms a fresh deadline for it.
	if !rounds[1].deadline.After(rounds[0].deadline) {
		t.Fatalf("resumed attempt did not re-arm a fresh deadline: first=%v second=%v", rounds[0].deadline, rounds[1].deadline)
	}
}

// TestEnginePromptLimitsUseEarlierContextDeadline is AC3: when the attempt
// context carries a deadline earlier than the configured cap, the rendered
// remaining time follows ctx.Deadline(), never a second computation of the
// configured timeout. It exercises the shared composition seam directly.
func TestEnginePromptLimitsUseEarlierContextDeadline(t *testing.T) {
	capture := &limitsCapture{}
	factory := runcomposition.EngineFactoryFromRegistry(limitsRegistry(t, capture))
	engine, err := factory("native")
	if err != nil {
		t.Fatal(err)
	}
	// The configured cap is one hour; the attempt context deadline is 90s.
	parent, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	ctx, release := executor.ExecutionLaunchAttemptContext(parent, time.Hour)
	defer release()
	lease := executor.TaskLease{RequiredEngine: "native", TaskSpec: []byte(`{"task":{"id":"fixture"}}`)}
	lease.Contract.ExecutionTimeout = time.Hour
	if _, err := engine.Execute(ctx, lease, &executor.Workspace{RootDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	got := capture.snapshot()[0]
	if !got.hasDeadline || !got.limits.Deadline.Equal(got.deadline) {
		t.Fatalf("limits deadline %v is not ctx deadline %v", got.limits.Deadline, got.deadline)
	}
	if got.limits.Deadline.After(time.Now().Add(5 * time.Minute)) {
		t.Fatalf("limits used the configured hour, not the earlier ctx deadline: %v", got.limits.Deadline)
	}
}

// TestEnginePromptLimitsSpoofedSpecIgnored proves a task-spec "limits" object
// cannot set the runner-owned field. The lease carries no revision, so nothing
// in composition overwrites a spoofed revision count; only json:"-" keeps it
// out.
func TestEnginePromptLimitsSpoofedSpecIgnored(t *testing.T) {
	capture := &limitsCapture{}
	factory := runcomposition.EngineFactoryFromRegistry(limitsRegistry(t, capture))
	engine, err := factory("native")
	if err != nil {
		t.Fatal(err)
	}
	ctx, release := executor.ExecutionLaunchAttemptContext(t.Context(), time.Hour)
	defer release()
	lease := executor.TaskLease{
		RequiredEngine: "native",
		TaskSpec:       []byte(`{"task":{"id":"fixture"},"limits":{"deadline":"1999-01-01T00:00:00Z","revision_used":99,"revision_limit":99}}`),
	}
	if _, err := engine.Execute(ctx, lease, &executor.Workspace{RootDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	rounds := capture.snapshot()
	if len(rounds) != 1 {
		t.Fatalf("adapter invocations = %d", len(rounds))
	}
	got := rounds[0]
	if got.limits.RevisionUsed != 0 || got.limits.RevisionLimit != 0 {
		t.Fatalf("spoofed revision limits reached the quest: %+v", got.limits)
	}
	if got.limits.Deadline.Equal(time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatal("spoofed deadline reached the quest")
	}
	if !got.limits.Deadline.Equal(got.deadline) {
		t.Fatalf("deadline %v is not ctx deadline %v", got.limits.Deadline, got.deadline)
	}
}

// TestEnginePromptRevisionWordingFollowsWorkflowLease pins the qualification at
// the composition seam: a workflow lease can cap a stage below the lease-wide
// budget, so its revision line must say so; a non-workflow lease keeps the
// plain line.
func TestEnginePromptRevisionWordingFollowsWorkflowLease(t *testing.T) {
	revisionSpec := []byte(`{"task":{"id":"fixture"},"revision":{"attempt":1,"gate_name":"inspect"}}`)
	for _, tc := range []struct {
		name         string
		workflow     *executor.WorkflowSpec
		wantContains string
		wantAbsent   string
	}{
		{
			name:         "workflow lease qualifies the lease-wide count",
			workflow:     &executor.WorkflowSpec{ProcessYAML: revisionRoundsWorkflow, StartState: "alpha", TargetState: "omega"},
			wantContains: "- Revisions: 1 used, 2 remaining across this lease; this stage may set a lower limit",
			wantAbsent:   "Revision rounds:",
		},
		{
			name:         "non-workflow lease keeps the plain count",
			workflow:     nil,
			wantContains: "- Revision rounds: 1 used, 2 remaining",
			wantAbsent:   "across this lease",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := &limitsCapture{}
			factory := runcomposition.EngineFactoryFromRegistry(limitsRegistry(t, capture))
			engine, err := factory("native")
			if err != nil {
				t.Fatal(err)
			}
			ctx, release := executor.ExecutionLaunchAttemptContext(t.Context(), time.Hour)
			defer release()
			lease := executor.TaskLease{RequiredEngine: "native", TaskSpec: revisionSpec, Workflow: tc.workflow}
			lease.Contract.RevisionBudget = 3
			if _, err := engine.Execute(ctx, lease, &executor.Workspace{RootDir: t.TempDir()}); err != nil {
				t.Fatal(err)
			}
			got := capture.snapshot()[0]
			if !strings.Contains(got.rendered, tc.wantContains) {
				t.Fatalf("revision wording missing %q:\n%s", tc.wantContains, got.rendered)
			}
			if strings.Contains(got.rendered, tc.wantAbsent) {
				t.Fatalf("revision wording unexpectedly contains %q:\n%s", tc.wantAbsent, got.rendered)
			}
		})
	}
}

// TestEnginePromptRevisionWordingForStageMaxRevisionRounds builds a lease whose
// workflow declares execution.max_revision_rounds on its executing stage. The
// stage itself is not reachable here, so the composition only marks the lease
// as stage-capable and the prompt qualifies the lease-wide count.
func TestEnginePromptRevisionWordingForStageMaxRevisionRounds(t *testing.T) {
	capture := &limitsCapture{}
	factory := runcomposition.EngineFactoryFromRegistry(limitsRegistry(t, capture))
	engine, err := factory("native")
	if err != nil {
		t.Fatal(err)
	}
	ctx, release := executor.ExecutionLaunchAttemptContext(t.Context(), time.Hour)
	defer release()
	lease := executor.TaskLease{
		RequiredEngine: "native",
		TaskSpec:       []byte(`{"task":{"id":"fixture"},"revision":{"attempt":2,"gate_name":"inspect"}}`),
		Workflow:       &executor.WorkflowSpec{ProcessYAML: revisionRoundsWorkflow, StartState: "alpha", TargetState: "omega"},
	}
	lease.Contract.RevisionBudget = 5
	if _, err := engine.Execute(ctx, lease, &executor.Workspace{RootDir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	got := capture.snapshot()[0]
	if !got.limits.StageMayCapRevisions {
		t.Fatal("workflow lease did not mark the stage as possibly capping revisions")
	}
	if !strings.Contains(got.rendered, "- Revisions: 2 used, 3 remaining across this lease; this stage may set a lower limit") {
		t.Fatalf("stage max_revision_rounds lease did not qualify the count:\n%s", got.rendered)
	}
	if strings.Contains(got.rendered, "Revision rounds:") {
		t.Fatalf("stage max_revision_rounds lease used the plain wording:\n%s", got.rendered)
	}
}
