package executor

import (
	"context"
	"reflect"
	"sort"

	"wefthq.dev/weft/core/execproc"
)

// DrainEvidence is a local annotation, not a provider wire declaration.
type DrainEvidence struct {
	State    string
	Evidence []execproc.ProcessEvidence
	Reason   string
}

// DrainReasonNoEngineLaunch marks the terminal proof of an untouched collector.
const DrainReasonNoEngineLaunch = "no_engine_launch"

type ProcessDrainPolicy struct {
	Provider              string
	HoldsUnknown          bool
	AcceptsNoEngineLaunch bool
}
type ProcessDrainPolicyProvider interface{ ProcessDrainPolicy() ProcessDrainPolicy }
type ProcessDrainReporter interface {
	FailWithDrain(context.Context, string, string, DrainEvidence) error
	EscalateWithDrain(context.Context, string, EscalationEvent, DrainEvidence) error
}
type ProcessSettlementObserver interface {
	ObserveProcessSettlement(context.Context, LeaseBinding, DrainEvidence)
}
type processEvidenceKey struct{}
type processObserverKey struct{}
type processPolicyKey struct{}

func CloneDrainEvidence(d *DrainEvidence) *DrainEvidence {
	if d == nil {
		return nil
	}
	copy := *d
	copy.Evidence = make([]execproc.ProcessEvidence, len(d.Evidence))
	for i, e := range d.Evidence {
		copy.Evidence[i] = execproc.SnapshotProcessEvidence(e)
	}
	return &copy
}
func (s *AttemptDrain) Snapshot() DrainEvidence {
	if s == nil {
		return DrainEvidence{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "unavailable"}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshotLocked()
}

func (s *AttemptDrain) snapshotLocked() DrainEvidence {
	d := DrainEvidence{State: "proven_drained", Evidence: []execproc.ProcessEvidence{}}
	if len(s.scopes) == 0 || ProcessObservationFailure(s.cause) != nil {
		d.State = "unknown"
	}
	keys := make([]string, 0, len(s.scopes))
	for k := range s.scopes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		e := s.scopes[k]
		if e == nil {
			d.State = "unknown"
			d.Evidence = append(d.Evidence, execproc.ProcessEvidence{Nonce: k, Owned: []execproc.ProcessIdentity{}})
			continue
		}
		d.Evidence = append(d.Evidence, execproc.SnapshotProcessEvidence(*e))
		if !e.DrainKnown || (!e.Joined && !e.NotStarted) {
			d.State = "unknown"
		}
	}
	// A trusted observation may fail before the collector can finish. Preserve
	// every retained error snapshot as evidence too; it never becomes proof.
	var visit func(error)
	seen := map[error]bool{}
	visit = func(err error) {
		if err == nil {
			return
		}
		if reflect.TypeOf(err).Comparable() {
			if seen[err] {
				return
			}
			seen[err] = true
		}
		if observation, ok := err.(*execproc.ProcessObservationError); ok && observation.Evidence != nil {
			evidence := execproc.SnapshotProcessEvidence(*observation.Evidence)
			duplicate := false
			for _, prior := range d.Evidence {
				if reflect.DeepEqual(prior, evidence) {
					duplicate = true
					break
				}
			}
			if !duplicate {
				d.Evidence = append(d.Evidence, evidence)
			}
			d.State = "unknown"
		}
		switch e := err.(type) {
		case interface{ Unwrap() []error }:
			for _, child := range e.Unwrap() {
				visit(child)
			}
		case interface{ Unwrap() error }:
			visit(e.Unwrap())
		}
	}
	visit(s.cause)
	if d.State == "unknown" {
		d.Reason = "process_drain_unconfirmed"
	}
	return d
}

type terminalDrainSnapshot struct {
	evidence               DrainEvidence
	active                 bool
	unknown                bool
	noInvocation           bool
	allInvocationsObserved bool
}

func (s *AttemptDrain) terminalSnapshot() terminalDrainSnapshot {
	if s == nil {
		return terminalDrainSnapshot{evidence: s.Snapshot(), unknown: true}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	invocations := make(map[uint64]struct{}, len(s.scopeInvocations))
	for _, invocation := range s.scopeInvocations {
		if invocation != 0 {
			invocations[invocation] = struct{}{}
		}
	}
	return terminalDrainSnapshot{
		evidence:               s.snapshotLocked(),
		active:                 len(s.scopes) != 0 || s.cause != nil || s.fact.TimedOut,
		unknown:                s.unknownLocked(),
		noInvocation:           s.noInvocationLocked(),
		allInvocationsObserved: uint64(len(invocations)) == s.invocation,
	}
}
func WithProcessDrainEvidence(ctx context.Context, d DrainEvidence) context.Context {
	return context.WithValue(ctx, processEvidenceKey{}, CloneDrainEvidence(&d))
}
func ProcessDrainEvidenceFromContext(ctx context.Context) DrainEvidence {
	if p := preparedRunEventFromContext(ctx); p != nil && p.payload.ProcessDrain != nil {
		return *CloneDrainEvidence(p.payload.ProcessDrain)
	}
	if d, _ := ctx.Value(processEvidenceKey{}).(*DrainEvidence); d != nil {
		return *CloneDrainEvidence(d)
	}
	return AttemptDrainFromContext(ctx).Snapshot()
}
func CaptureProcessDrainContext(ctx context.Context, source TaskSource) context.Context {
	ctx = WithAttemptDrain(ctx)
	if p, ok := source.(ProcessDrainPolicyProvider); ok {
		policy := p.ProcessDrainPolicy()
		ctx = context.WithValue(ctx, processPolicyKey{}, policy)
		if policy.HoldsUnknown {
			return ctx
		}
		if o, ok := source.(ProcessSettlementObserver); ok {
			ctx = context.WithValue(ctx, processObserverKey{}, o)
		}
	}
	return ctx
}
func ObserveProcessSettlement(ctx context.Context, binding LeaseBinding) {
	if o, _ := ctx.Value(processObserverKey{}).(ProcessSettlementObserver); o != nil {
		d := ProcessDrainEvidenceFromContext(ctx)
		if d.State == "unknown" {
			o.ObserveProcessSettlement(ctx, binding, d)
		}
	}
}
func SameDrainEvidence(a, b *DrainEvidence) bool { return reflect.DeepEqual(a, b) }

// PreserveProcessDrainPort adds the separately captured port without erasing
// any existing output/state/audit capability or fabricating an absent one.
func PreserveProcessDrainPort(source TaskSource, port ProcessDrainReporter) TaskSource {
	if port == nil {
		return source
	}
	o, ho := source.(OutputReporter)
	st, hs := source.(WorkflowStateReporter)
	a, ha := source.(GateEvaluationRecorder)
	if ho && hs && ha {
		return struct {
			TaskSource
			ProcessDrainReporter
			OutputReporter
			WorkflowStateReporter
			GateEvaluationRecorder
		}{source, port, o, st, a}
	}
	if !ho && hs && ha {
		return struct {
			TaskSource
			ProcessDrainReporter
			WorkflowStateReporter
			GateEvaluationRecorder
		}{source, port, st, a}
	}
	if ho && !hs && ha {
		return struct {
			TaskSource
			ProcessDrainReporter
			OutputReporter
			GateEvaluationRecorder
		}{source, port, o, a}
	}
	if !ho && !hs && ha {
		return struct {
			TaskSource
			ProcessDrainReporter
			GateEvaluationRecorder
		}{source, port, a}
	}
	if ho && hs && !ha {
		return struct {
			TaskSource
			ProcessDrainReporter
			OutputReporter
			WorkflowStateReporter
		}{source, port, o, st}
	}
	if !ho && hs && !ha {
		return struct {
			TaskSource
			ProcessDrainReporter
			WorkflowStateReporter
		}{source, port, st}
	}
	if ho && !hs && !ha {
		return struct {
			TaskSource
			ProcessDrainReporter
			OutputReporter
		}{source, port, o}
	}
	if !ho && !hs && !ha {
		return struct {
			TaskSource
			ProcessDrainReporter
		}{source, port}
	}
	return source
}

// ProcessDrainPolicyFromContext returns the policy captured at acquisition.
func ProcessDrainPolicyFromContext(ctx context.Context) ProcessDrainPolicy {
	p, _ := ctx.Value(processPolicyKey{}).(ProcessDrainPolicy)
	return p
}
