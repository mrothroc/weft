package dispatch

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

// DispatchInput selects the same dispatch use case's placement. Ad hoc prompts
// are opaque execution input and never create a task.
type DispatchInput struct {
	// StartCommit pins an ad hoc workspace to an agreed full Git commit ID.
	StartCommit    string                          `json:",omitempty"`
	Reconcile      *daemonproto.ReconcileCondition `json:"reconcile,omitempty"`
	CheckReconcile func(context.Context) error     `json:"-"`
	FixBase        string                          `json:",omitempty"`
	FixFeedback    string                          `json:"-"`

	ClaimHandoff daemonproto.ClaimHandoff `json:",omitzero"`
	// Foreground hands final publication to the CLI renderer. It never changes admission identity.
	Foreground bool `json:"-"`
	EnqueueInput
	Placement      string
	StageRange     *worker.WorkflowRange `json:",omitempty"`
	ImageSelection string                `json:",omitempty"`
	// RunTimeout is the wall-clock budget for one ad hoc execution. Nil derives
	// one from the selected gate limits. It is host-only, never enqueued to a pool provider.
	RunTimeout *time.Duration `json:",omitempty"`
	// CommitIdentity is an explicit ad hoc override. Config defaults stay out of admission digests.
	CommitIdentity config.CommitIdentity `json:",omitzero"`
}

// prepareOverrides validates and freezes caller-supplied ad hoc options before admission.
func (input *DispatchInput) prepareOverrides() error {
	if input.StartCommit != "" && input.Placement != "adhoc" {
		return RefuseInput(ReasonFlagUnsupported, errors.New("start commit requires ad hoc placement"))
	}
	if input.Reconcile != nil && (input.Placement != "adhoc" || input.CheckReconcile == nil ||
		input.TaskID == "" || input.AdmissionKey == "" || input.Force || input.FixBase != "" ||
		input.StageRange != nil || input.Prompt != "" || input.ClaimHandoff != (daemonproto.ClaimHandoff{})) {
		return ErrReconcileChanged
	}
	if err := input.ValidateFix(); err != nil {
		return err
	}
	if input.ClaimHandoff != (daemonproto.ClaimHandoff{}) {
		handoff, err := ValidateClaimHandoff(input.Placement, input.TaskID, input.ClaimHandoff)
		if err != nil {
			return err
		}
		input.ClaimHandoff = handoff
	}
	if input.RunTimeout != nil {
		if input.Placement != "adhoc" {
			return RefuseInput(ReasonFlagUnsupported, errors.New("--timeout requires --placement adhoc"))
		}
		duration := *input.RunTimeout
		if duration <= 0 {
			return RefuseInput(ReasonTimeoutInvalid, errors.New("--timeout must be positive"))
		}
		input.RunTimeout = &duration
	}
	if input.CommitIdentity != (config.CommitIdentity{}) && input.Placement != "adhoc" {
		return RefuseInput(ReasonFlagUnsupported, errors.New("commit_identity requires placement adhoc"))
	}
	return nil
}

var ErrAdmissionUnconfirmed = errors.New("dispatch admission unconfirmed")
var ErrReconcileChanged = errors.New("reconciliation evidence changed")

// PreparationRefusal identifies a failure before submission. Uncertain journal
// writes and failed cleanup are excluded so a batch cannot proceed past them.
type PreparationRefusal struct{ Cause error }

func (e *PreparationRefusal) Error() string { return e.Cause.Error() }
func (e *PreparationRefusal) Unwrap() error { return e.Cause }

func (p *PreparedDispatch) reconcileIdentity(input DispatchInput) (any, error) {
	if p.workflow == nil || fmt.Sprintf("%x", sha256.Sum256([]byte(p.workflow.ProcessYAML))) != input.Reconcile.Workflow {
		return nil, ErrReconcileChanged
	}
	frozen := p.input
	frozen.AdmissionKey = ""
	return struct {
		Input    DispatchInput
		Workflow *executor.WorkflowSpec
		Store    string
	}{frozen, p.workflow, p.storeID}, nil
}

func (p *PreparedDispatch) admitAdhoc(ctx context.Context, candidate admissionstore.Candidate) (*PreparedDispatch, error) {
	s, input := p.service, p.input
	// Only now create the keyed store directory and its source marker: the
	// preflight must be able to refuse without any effect, and the marker
	// must exist before the admission journal writes into the same store.
	if input.Reconcile != nil {
		if err := input.CheckReconcile(ctx); err != nil {
			return nil, errors.Join(ErrReconcileChanged, err)
		}
	}
	ensured, err := adhocstate.Ensure(ctx, s.deps.Adhoc.RuntimeInputs, p.input.Root)
	if err != nil {
		return nil, err
	}
	p.storeRoot = ensured.StoreRoot
	p.admission, p.owner, err = s.journalAt(p.storeRoot).Resolve(ctx, candidate, s.mintRunID)
	if err != nil && input.Reconcile != nil {
		// Journal failure cannot establish whether the admission committed.
		return nil, errors.Join(ErrAdmissionUnconfirmed, err)
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}
