package tasks

import "context"

// ClaimAuthorshipDenied distinguishes a policy refusal from unavailable evidence.
type ClaimAuthorshipDenied struct{ Outcome, Reason string }

func (e *ClaimAuthorshipDenied) Error() string { return e.Reason + ": " + ErrInvalid.Error() }
func (e *ClaimAuthorshipDenied) Unwrap() error { return ErrInvalid }

// ClaimAuthorshipOutcomeMatch is the dependency-neutral spelling of the
// ordinary verified-continuity outcome. The SDLC contract owns the complete
// outcome enum; the shared handler uses this value to keep common-path
// logging quiet while still reporting the evaluated outcome in the response.
const ClaimAuthorshipOutcomeMatch = "MATCH"

// ClaimAuthorshipOutcomeNotApplicable is the other common-path outcome: no approved
// design governs the claim, so there was no authorship question to answer.
//
// It is named here for one reason — MOST tasks never enter the design path, so
// treating it as noteworthy would emit an INFO line on essentially every claim
// in the system. A log that fires on the common path trains operators to ignore
// it, which costs exactly the signal the noteworthy outcomes are for.
const ClaimAuthorshipOutcomeNotApplicable = "NOT_APPLICABLE"

// ClaimAuthorshipOutcomeWaived identifies a claim admitted by an explicit,
// audited authorship handoff. Every evaluated outcome is response-worthy;
// only WAIVED is subject to the handler's mandatory status audit guarantee.
const ClaimAuthorshipOutcomeWaived = "WAIVED"

// ClaimWaiver carries neutral in-flight handoff intent. A waiver authorises
// ONE specific claim, so it travels WITH the action rather than being read
// from storage, following the ReleaseTransitionIntent precedent. Actor and
// Reason reuse the design_cleared_by / design_cleared_reason vocabulary from
// ADR 0001 decision 4.
type ClaimWaiver struct {
	Actor  string
	Reason string
}

type claimOptions struct {
	waiver ClaimWaiver
}

// ClaimOption configures one Claim invocation. Keeping options variadic lets
// every existing three-argument caller retain its source-compatible ordinary
// claim while explicit action intent can travel with a particular claim.
type ClaimOption func(*claimOptions)

// WithClaimWaiver attaches an audited authorship handoff to one claim.
func WithClaimWaiver(w ClaimWaiver) ClaimOption {
	return func(o *claimOptions) {
		o.waiver = w
	}
}

// ClaimAuthorshipSummary is the response-safe projection of every evaluated,
// admitted authorship result, including MATCH and NOT_APPLICABLE.
type ClaimAuthorshipSummary struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

// ClaimAuthorshipResult separates permission from classification. A permitted
// claim can still be noteworthy (for example, historical evidence may be
// absent), so callers must not reduce this result to a single boolean.
type ClaimAuthorshipResult struct {
	Allow   bool
	Outcome string

	// Reason is operator-facing and MUST be self-describing: it names the
	// subject task and says what to do next, because the claim pipeline emits
	// it VERBATIM rather than wrapping it with context of its own. An
	// implementation returning a bare fragment ("mismatch") produces an error
	// an operator cannot act on.
	Reason string
}

// ClaimAuthorshipPolicy is the dependency-neutral claim-time policy seam.
// Implementations collect their own authorship evidence and map their domain
// result onto plain fields; this shared package deliberately imports no SDLC
// contract.
//
// Cloud vendors this package and owns an independent storage adapter. Keeping
// the interface storage-free lets cloud wire the same claim pipeline without
// inheriting weft-local's model or database.
type ClaimAuthorshipPolicy interface {
	CheckClaimAuthorship(ctx context.Context, task *Task, claimant string, waiver ClaimWaiver) (ClaimAuthorshipResult, error)
}
