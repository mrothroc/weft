package executor

import (
	"context"
	"errors"
	"slices"
	"sort"
	"sync"

	"github.com/google/uuid"
)

const (
	ExecutionEvidenceVersion    = 1
	EvidenceProviderAuth        = "provider_auth"
	EvidenceProviderUnavailable = "provider_unavailable"
	EvidenceZeroCompletions     = "zero_completions"
	EvidenceUnavailable         = "evidence_unavailable"
)

// ExecutionObservation is an internal, launch-local fact. A nil count means
// unknown. A pointer to zero means a settled stream proved zero completions.
// Only known, positive, non-failing observations reach a Complete payload.
type ExecutionObservation struct {
	SuccessfulCompletions *uint32
	FailureCode           string
}

type executionEvidenceKey struct{}
type executionObservationKey struct{}

type executionObservationSlot struct {
	id          string
	engine      string
	binding     LeaseBinding
	mu          sync.Mutex
	published   bool
	finished    bool
	acceptable  bool
	observation ExecutionObservation
}

// PublishExecutionObservation accepts at most one observation for this launch.
// The context carries the host's slot, including its identity. Adapters supply
// only the observation and cannot choose or replace stage or grant identity.
func PublishExecutionObservation(ctx context.Context, observation ExecutionObservation) {
	slot, _ := ctx.Value(executionObservationKey{}).(*executionObservationSlot)
	binding, bound := LeaseBindingFromContext(ctx)
	if slot == nil || !bound || !slot.binding.Equal(binding) {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.published || slot.finished {
		return
	}
	slot.published = true
	slot.observation = observation
	if observation.SuccessfulCompletions != nil {
		slot.observation.SuccessfulCompletions = new(*observation.SuccessfulCompletions)
	}
}

// ExecutionEvidenceCollector belongs to one runner and captured acquisition.
type ExecutionEvidenceCollector struct {
	binding  LeaseBinding
	engines  map[string]bool
	required map[string]*executionObservationSlot
}

// WithExecutionEvidenceCollector starts a fresh collection for a declared profile.
func WithExecutionEvidenceCollector(ctx context.Context, binding LeaseBinding, engine string, versions []int) context.Context {
	return WithStagedExecutionEvidenceCollector(ctx, binding, map[string][]int{engine: versions})
}

// WithStagedExecutionEvidenceCollector registers version support for each
// effective stage engine. Required stages are still selected by the runner.
func WithStagedExecutionEvidenceCollector(ctx context.Context, binding LeaseBinding, versions map[string][]int) context.Context {
	engines := make(map[string]bool)
	for engine, supported := range versions {
		if slices.Contains(supported, ExecutionEvidenceVersion) {
			engines[engine] = true
		}
	}
	if len(engines) > 0 {
		return context.WithValue(ctx, executionEvidenceKey{}, &ExecutionEvidenceCollector{
			binding: binding, engines: engines, required: make(map[string]*executionObservationSlot),
		})
	}
	if ExecutionEvidenceCollectorFromContext(ctx) != nil {
		return context.WithValue(ctx, executionEvidenceKey{}, (*ExecutionEvidenceCollector)(nil))
	}
	return ctx
}

// ExecutionEvidenceCollectorFromContext returns the current runner's collection.
func ExecutionEvidenceCollectorFromContext(ctx context.Context) *ExecutionEvidenceCollector {
	c, _ := ctx.Value(executionEvidenceKey{}).(*ExecutionEvidenceCollector)
	return c
}

// Require records a work stage that the admitted route cannot avoid.
func (c *ExecutionEvidenceCollector) Require(stage string) {
	if c != nil {
		c.required[stage] = nil
	}
}

// Satisfied records a final visit that the runner completed without an engine.
func (c *ExecutionEvidenceCollector) Satisfied(stage string) {
	if c != nil {
		delete(c.required, stage)
	}
}

// Begin supersedes any previous observation for the stage before executing.
// A stage on an unsupported profile remains uncovered by this v1 report.
func (c *ExecutionEvidenceCollector) Begin(ctx context.Context, stage, engine string) (context.Context, func(error)) {
	if c == nil {
		return ctx, func(error) {}
	}
	c.Require(stage)
	binding, bound := LeaseBindingFromContext(ctx)
	if !bound || !c.binding.Equal(binding) || !c.engines[engine] || !validExecutionEvidenceID(stage) {
		return ctx, func(error) {}
	}
	slot := &executionObservationSlot{id: uuid.NewString(), engine: engine, binding: c.binding}
	c.required[stage] = slot
	return context.WithValue(ctx, executionObservationKey{}, slot), func(err error) {
		slot.mu.Lock()
		defer slot.mu.Unlock()
		slot.finished = true
		slot.acceptable = err == nil
	}
}

// Build runs before preparation. The finalizer independently checks the report
// against its captured grant and freezes the resulting terminal payload.
func (c *ExecutionEvidenceCollector) Build(binding LeaseBinding) (*ExecutionEvidence, error) {
	if c == nil {
		return nil, nil
	}
	unavailable := &RunStateRecoveryError{Err: errors.New(EvidenceUnavailable)}
	if !c.binding.Equal(binding) || len(c.required) == 0 || len(c.required) > 32 {
		return nil, unavailable
	}
	stages := make([]string, 0, len(c.required))
	for stage := range c.required {
		stages = append(stages, stage)
	}
	sort.Strings(stages)
	invocations := make([]ExecutionEvidenceInvocation, 0, len(stages))
	var engine string
	for _, stage := range stages {
		slot := c.required[stage]
		// The v1 report has one engine identity for all its invocations.
		if slot == nil || (len(invocations) != 0 && engine != slot.engine) {
			return nil, unavailable
		}
		engine = slot.engine
		slot.mu.Lock()
		count, failure, accepted := slot.observation.SuccessfulCompletions, slot.observation.FailureCode, slot.finished && slot.acceptable
		slot.mu.Unlock()
		if !accepted || count == nil || *count == 0 || failure != "" {
			return nil, unavailable
		}
		invocations = append(invocations, ExecutionEvidenceInvocation{StageID: stage, InvocationID: slot.id, SuccessfulCompletions: new(*count)})
	}
	evidence, err := BuildExecutionEvidence(binding, engine, invocations)
	if err != nil {
		return nil, &RunStateRecoveryError{Err: err}
	}
	return evidence, nil
}
