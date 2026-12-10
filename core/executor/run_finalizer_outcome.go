package executor

import (
	"context"
	"errors"
	"sync"
)

// TerminalOutcomeLatch owns acceptance and loss arbitration for one acquisition.
// Transport callers serialize their receipt bookkeeping before entering it;
// none of its methods calls a transport, observer or provider while locked.
type TerminalOutcomeLatch struct {
	processDrainContext                            context.Context
	lossDrain                                      *DrainEvidence
	mu                                             sync.Mutex
	binding                                        LeaseBinding
	accepted, confirmed, prepared, retired, single bool
	kind                                           TerminalReportKind
	loss                                           *LeaseLostError
	lateLoss                                       *LeaseLoss
	diagnostics                                    uint64
	acceptedResult                                 error
	confirmationTransitions                        uint64
}

func NewTerminalOutcomeLatch(binding LeaseBinding) *TerminalOutcomeLatch {
	return &TerminalOutcomeLatch{binding: binding}
}
func (l *TerminalOutcomeLatch) Binding() LeaseBinding { return l.binding }

// TerminalReportFacts are transport facts, not an outcome precedence decision.
type TerminalReportFacts struct {
	Active, Settling, Prepared, ReceiptComplete, InFlight bool
	Unavailable                                           error
}

func (l *TerminalOutcomeLatch) BeginReport(kind TerminalReportKind, facts TerminalReportFacts) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	reserved := facts.Settling && !l.confirmed && l.kind == "" && kind != ""
	prepared := facts.Prepared && facts.Settling && !facts.ReceiptComplete && !facts.InFlight
	if l.confirmed || l.accepted {
		return facts.Unavailable
	}
	if !reserved && !prepared {
		if l.loss != nil {
			return l.loss
		}
		if !facts.Active {
			return facts.Unavailable
		}
	}
	if facts.InFlight {
		return facts.Unavailable
	}
	l.kind, l.prepared = kind, facts.Prepared
	return nil
}

// Acknowledge records received acceptance even when Runtime delivery races loss.
// Legacy unprepared callers retain their earlier loss-before-ack semantics.
func (l *TerminalOutcomeLatch) Acknowledge(facts TerminalReportFacts) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !facts.Prepared && !l.single && l.loss != nil {
		return false, l.loss
	}
	if !facts.Settling && !facts.Prepared && !l.single {
		return false, facts.Unavailable
	}
	l.accepted = true
	if !facts.Prepared || facts.ReceiptComplete {
		if !l.confirmed {
			l.confirmed = true
			l.confirmationTransitions++
		}
	}
	if l.loss != nil {
		return false, l.loss
	}
	return l.confirmed, nil
}
func (l *TerminalOutcomeLatch) DeferLocalStop(cause error, facts TerminalReportFacts) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return facts.Prepared && facts.Settling && !facts.ReceiptComplete && !errors.Is(cause, context.DeadlineExceeded)
}
func (l *TerminalOutcomeLatch) ObserveLoss(candidate *LeaseLostError, renewal bool) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	legacyAccepted := !l.single && !l.prepared && l.accepted
	if l.retired || l.loss != nil || l.confirmed || (legacyAccepted && (renewal || candidate.Loss.Reason == LeaseLossCancelled)) {
		l.diagnostics++
		// A loss rejected because a terminal is already confirmed is kept,
		// first one only, so the finalizer can report it as superseded.
		if l.confirmed && !l.retired && l.loss == nil && l.lateLoss == nil {
			late := candidate.Loss
			l.lateLoss = &late
		}
		return false
	}
	l.loss = candidate
	if l.processDrainContext != nil && ProcessDrainPolicyFromContext(l.processDrainContext).HoldsUnknown {
		d := ProcessDrainEvidenceFromContext(l.processDrainContext)
		l.lossDrain = CloneDrainEvidence(&d)
	}
	return true
}
func (l *TerminalOutcomeLatch) Confirmed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.confirmed
}
func (l *TerminalOutcomeLatch) Accepted() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.accepted
}
func (l *TerminalOutcomeLatch) CanCleanup() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.loss == nil && l.confirmed
}
func (l *TerminalOutcomeLatch) LossError() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.loss != nil {
		return l.loss
	}
	return nil
}

// selectedLoss returns the loss that won the latch, or else the first loss
// rejected after terminal confirmation.
func (l *TerminalOutcomeLatch) selectedLoss() *LeaseLoss {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.loss != nil {
		loss := l.loss.Loss
		return &loss
	}
	if l.lateLoss != nil {
		loss := *l.lateLoss
		return &loss
	}
	return nil
}
func (l *TerminalOutcomeLatch) AdmissionError(cause error) error {
	if loss := l.LossError(); loss != nil {
		return loss
	}
	return cause
}
func (l *TerminalOutcomeLatch) Retire() { l.mu.Lock(); l.retired = true; l.mu.Unlock() }
func (l *TerminalOutcomeLatch) bindFinalization(result error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.single {
		l.single = true
		l.acceptedResult = result
	}
}
func (l *TerminalOutcomeLatch) resolveResult(cause error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.single && l.confirmed {
		return l.acceptedResult
	}
	return cause
}

// TerminalOutcomeSnapshot exposes evidence without permitting state mutation.
type TerminalOutcomeSnapshot struct {
	Accepted, Confirmed     bool
	Diagnostics             uint64
	ConfirmationTransitions uint64
	Loss                    error
}

func (l *TerminalOutcomeLatch) Snapshot() TerminalOutcomeSnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	var loss error
	if l.loss != nil {
		loss = l.loss
	}
	return TerminalOutcomeSnapshot{Accepted: l.accepted, Confirmed: l.confirmed, Diagnostics: l.diagnostics, Loss: loss, ConfirmationTransitions: l.confirmationTransitions}
}

type terminalOutcomeKey struct{}

// TerminalOutcomeProvider supplies the same owner used by lease admission.
type TerminalOutcomeProvider interface{ TerminalOutcomeLatch() *TerminalOutcomeLatch }

func (l *TerminalOutcomeLatch) LossProcessDrain() *DrainEvidence {
	l.mu.Lock()
	defer l.mu.Unlock()
	return CloneDrainEvidence(l.lossDrain)
}

func WithTerminalOutcomeLatch(ctx context.Context, latch *TerminalOutcomeLatch) context.Context {
	if latch != nil {
		latch.mu.Lock()
		if latch.loss == nil {
			latch.processDrainContext = ctx
		}
		latch.mu.Unlock()
	}

	return context.WithValue(ctx, terminalOutcomeKey{}, latch)
}
func TerminalOutcomeLatchFromContext(ctx context.Context) *TerminalOutcomeLatch {
	if ctx == nil {
		return nil
	}
	latch, _ := ctx.Value(terminalOutcomeKey{}).(*TerminalOutcomeLatch)
	return latch
}

// CheckRunAuthority is the ordinary-effect seam for output and retry helpers.
// Final-result arbitration remains with RunFinalizer and its captured owner.
func CheckRunAuthority(ctx context.Context, cause error) error {
	latch := TerminalOutcomeLatchFromContext(ctx)
	loss := leaseLossCause(ctx, cause)
	if latch != nil {
		if latch.Confirmed() {
			return nil
		}
		if prior := latch.LossError(); prior != nil {
			return prior
		}
	}
	return loss
}

func (l *TerminalOutcomeLatch) replaceSelection(result error) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.accepted || l.confirmed || l.loss != nil {
		return errors.New("terminal selection already submitted")
	}
	l.acceptedResult = result
	return nil
}

// recoveryOutcome reports typed outcomes that keep their classification over a
// lease loss: each forbids further reports and destructive cleanup.
func recoveryOutcome(err error) bool {
	if TerminalReportWasUnsubmitted(err) {
		return true
	}
	var effect *ExternalEffectRecoveryError
	if errors.As(err, &effect) {
		return true
	}
	var artifact *ArtifactRecoveryError
	if errors.As(err, &artifact) {
		return true
	}
	var terminal *TerminalReportError
	var audit *GateEvaluationRecoveryError
	var workspace *WorkspaceResultRecoveryError
	return errors.As(err, &terminal) || errors.As(err, &audit) || errors.As(err, &workspace)
}

// ResolveRunOutcome delegates caller precedence to the captured outcome owner.
func ResolveRunOutcome(ctx context.Context, cause error) error {
	if recoveryOutcome(cause) {
		return cause
	}
	if owner := TerminalOutcomeLatchFromContext(ctx); owner != nil {
		if owner.Confirmed() {
			return owner.resolveResult(cause)
		}
		if lost := owner.LossError(); lost != nil {
			return lost
		}
	}
	if lost := leaseLossCause(ctx, cause); lost != nil {
		return lost
	}
	return cause
}
