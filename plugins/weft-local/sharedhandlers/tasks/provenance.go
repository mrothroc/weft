// File-level note: this file owns the domain-neutral completion-policy hook.
// A downstream consumer vendors this package and installs its design-completion policy at
// this seam, so the hook remains even though weft-local no longer installs a
// completion policy here.
//
// Bypass intent flows as an EXPLICIT functional-option parameter on the
// shared Complete pipeline (CompleteOption / WithCompletionBypass), the
// direct sibling of the release-side service.ReleaseTransitionIntent +
// service.WithTransitionIntent. The former context-key side channel
// (the completionBypassKey carrier) has been removed: passing a
// CompletionBypass on a context.Value no longer has any effect, so the
// pipeline is fail-closed by construction — the zero value (no option)
// means "no bypass intent" and the policy runs normally.

package tasks

import (
	"context"
)

// ProvenanceResult is the deliberately small result shared completion policies
// return. OK=false MUST carry a self-describing Reason; the handler surfaces it
// while preserving ErrInvalid for callers that branch on the error class.
type ProvenanceResult struct {
	OK     bool
	Reason string
}

// CompletionProvenancePolicy is the domain-neutral hook the shared
// Complete pipeline calls after auth but before the lifecycle write.
// Implementations decide whether completion may proceed using evidence owned
// by their plugin.
//
// The interface signature carries forceBypass alongside the task so the
// operator's in-flight bypass intent — supplied explicitly via the
// WithCompletionBypass option on Complete — can flow through to the
// underlying policy.
//
// When the policy returns OK=false, the shared handler rejects the
// completion with ErrInvalid wrapping the Reason.
type CompletionProvenancePolicy interface {
	CheckTaskProvenance(ctx context.Context, task *Task, forceBypass bool) (ProvenanceResult, error)
}

// CompletionBypass carries operator-side in-flight intent to a completion
// policy. Force plus Operator + Reason flow into the policy and audit surfaces.
//
// Empty value (the zero CompletionBypass) means "no bypass intent";
// the policy runs normally.
type CompletionBypass struct {
	Force    bool
	Operator string
	Reason   string
}

// CompleteOption configures optional behavior on Handler.Complete. It is
// the task-completion analog of service.ReleaseUpdateOption.
type CompleteOption func(*completeConfig)

// completeConfig accumulates the resolved options for a single Complete
// call. The zero value carries no bypass intent (fail-closed).
type completeConfig struct {
	bypass CompletionBypass
}

// WithCompletionBypass attaches explicit operator bypass intent to a
// completion call. Callers that complete a task with any bypass knob set
// MUST use this option; there is no longer a context-key side channel.
// Mirrors service.WithTransitionIntent on ReleaseService.Update.
func WithCompletionBypass(b CompletionBypass) CompleteOption {
	return func(c *completeConfig) {
		c.bypass = b
	}
}

// resolveCompleteConfig applies the supplied options onto a fresh
// completeConfig. The zero value (no options) yields the zero
// CompletionBypass — i.e. no bypass intent.
func resolveCompleteConfig(opts []CompleteOption) completeConfig {
	var c completeConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&c)
		}
	}
	return c
}
