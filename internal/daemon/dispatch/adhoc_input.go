package dispatch

import (
	"errors"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/config"
)

// DispatchInput selects the same dispatch use case's placement. Ad hoc prompts
// are opaque execution input and never create a task.
type DispatchInput struct {
	FixBase     string `json:",omitempty"`
	FixFeedback string `json:"-"`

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
