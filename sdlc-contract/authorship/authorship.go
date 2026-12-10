// Package authorship is the CROSS-PLUGIN contract for design-primer
// authorship continuity (ADR 0001).
//
// # What this package is for
//
// The property being enforced is authorship continuity: the agent that
// implements a design is the agent that authored it and carried it through
// review. The failure it prevents is an orchestrator writing the design
// itself, getting it approved, then spawning a different implementation agent
// that ignores it.
//
// Both SDLC plugins (weft-local and the cloud plugin) must enforce this
// identically. A guarantee that holds in one plugin and not the other is
// worthless, because an orchestrator would simply delegate under whichever
// plugin does not enforce it. weft-local and the cloud plugin have different
// review mechanisms (deterministic vs agentic) and, today, structurally
// different claim pipelines — but the authorship question is the same in
// both: WHO WROTE the approved design, not HOW it was reviewed. So the
// decision lives here, once, as data plus one pure function, and each plugin
// is pinned to it by iterating Cases in its own test suite.
//
// This package is deliberately stdlib-only and imports no testing machinery,
// so it can be vendored into either plugin without dragging dependencies or
// registering test flags.
//
// # What this package is NOT
//
// Evaluate is a pure decision over already-gathered evidence. It performs no
// I/O and therefore CANNOT distinguish "the store said no" from "the store
// was unreachable". That distinction is the CALLER's responsibility and it
// matters: the sibling precondition approvedDesignIfRequired was fixed once
// for exactly that fail-open. A caller whose evidence source is unavailable
// MUST fail closed before calling Evaluate rather than passing zero-valued
// Evidence, which would read as OutcomeUndetermined and be ALLOWED.
package authorship

import "strings"

// Outcome classifies the authorship evidence for one claim attempt.
//
// ADR 0001 and its cutover follow-up require that MATCH,
// MISMATCH and UNDETERMINED be distinguishable, because a substrate that
// never recorded authorship produces an absence that looks exactly like a
// violation. AN ABSENT ROW IS NOT EVIDENCE OF AN ABSENT EVENT.
//
// Two further outcomes exist because folding them into the required three
// would each be a lie:
//
//   - OutcomeNotApplicable folded into OutcomeMatch would report that
//     authorship was verified on a task that never had a design at all.
//   - OutcomeWaived folded into OutcomeMatch would erase an audited handoff
//     from the record, and the handoff is precisely the event an operator
//     needs to see.
type Outcome string

const (
	// OutcomeNotApplicable: no approved design governs this claim, so there
	// is no authorship to check. Whether an approved design was REQUIRED is a
	// different question owned by approved_design_if_required; this predicate
	// must not double-gate it, or a single missing design would produce two
	// unrelated refusals.
	OutcomeNotApplicable Outcome = "NOT_APPLICABLE"

	// OutcomeMatch: an approved design records an author, and the claimant is
	// that author. This is the common path under claim continuity.
	OutcomeMatch Outcome = "MATCH"

	// OutcomeWaived: the claimant is NOT the author, but an audited waiver
	// naming an actor and a reason accompanies the handoff. Allowed, and
	// deliberately reported under its own name so the handoff stays visible.
	OutcomeWaived Outcome = "WAIVED"

	// OutcomeUndetermined: an approved design exists but records NO author,
	// so the evidence needed to decide was never captured. This is not the
	// same as evidence of a violation, and it is not a store failure either.
	OutcomeUndetermined Outcome = "UNDETERMINED"

	// OutcomeMismatch: an approved design records an author, the claimant is
	// someone else, and no audited waiver covers the handoff. This is the
	// violation ADR 0001 exists to refuse.
	OutcomeMismatch Outcome = "MISMATCH"
)

// Evidence is the already-gathered input to Evaluate. Every field is a fact
// each plugin can produce from its own store through its own read surface;
// no field names a storage mechanism, so the two plugins can differ
// completely in how they obtain them.
type Evidence struct {
	// TaskID identifies the subject; used only to build messages.
	TaskID string

	// ApprovedDesignExists reports whether an APPROVED design governs this
	// task. False short-circuits to OutcomeNotApplicable.
	ApprovedDesignExists bool

	// DesignAuthor is the recorded author of that approved design.
	//
	// EMPTY IS MEANINGFUL AND IS NOT A BUG. It means authorship was never
	// recorded for this design — the design predates authorship capture.
	// It must never be treated as "the author is nobody, therefore the
	// claimant is not the author"; that reasoning turns missing evidence
	// into a violation.
	DesignAuthor string

	// Claimant is the agent attempting to claim the implementation work.
	// Empty is a CALLER BUG, not a historical gap: every claim surface
	// requires an agent id before reaching this point. It is therefore
	// treated as fail-closed rather than as UNDETERMINED.
	Claimant string

	// WaiverActor and WaiverReason carry an audited handoff, reusing the
	// shape already established by design_cleared_by / design_cleared_reason
	// rather than inventing a second waiver vocabulary. BOTH must be
	// non-empty for the waiver to count: an actor with no reason is not an
	// audit record, it is a rubber stamp.
	WaiverActor  string
	WaiverReason string
}

// Result is Evaluate's decision.
//
// Allow answers "may this claim proceed". Outcome answers "on what grounds",
// and Reason is operator-facing text. The two are reported separately
// because a permitted claim can still be one an operator needs to see:
// OutcomeWaived and OutcomeUndetermined both allow, for entirely different
// reasons, and a single opaque "allowed" would hide both.
type Result struct {
	Outcome Outcome
	Allow   bool
	Reason  string
}

// Evaluate applies the authorship-continuity decision to gathered evidence.
//
// Decision order, and why it is this order:
//
//  1. No approved design               -> NOT_APPLICABLE, allow.
//  2. Empty claimant                   -> MISMATCH, refuse (caller bug, fail closed).
//  3. Author never recorded            -> UNDETERMINED, ALLOW (see below).
//  4. Author == claimant               -> MATCH, allow.
//  5. Audited waiver present           -> WAIVED, allow.
//  6. Otherwise                        -> MISMATCH, refuse.
//
// Step 3 precedes step 5 deliberately: a waiver cannot meaningfully excuse a
// handoff from an author nobody recorded, and consuming a waiver there would
// make the audit trail claim more than it knows.
//
// # Why UNDETERMINED is ALLOWED, argued rather than asserted
//
// The "inability to evaluate is not a PASS" principle is the governing
// principle and it pushes toward refusing. It does not settle this case, and
// the difference is the whole point:
//
//   - that principle governs evidence that SHOULD exist and could not be read — a
//     store that is down, a query that failed. Refusing is right there,
//     because retrying later can succeed. Evaluate's callers must still fail
//     closed on that condition, before calling Evaluate at all.
//   - An unrecorded author is evidence that WAS NEVER CAPTURABLE. There is no
//     source to reconstruct it from and no backfill can invent one. Refusing
//     does not protect anything; it permanently blocks work on a population
//     that can never produce the evidence, and it would have blocked
//     already-deployed releases. It is also indistinguishable, to the
//     operator, from a genuine violation — which is the defect family this
//     work exists to eliminate.
//
// The decisive property is that this population is CLOSED AND SHRINKING. The
// design-store boundary now refuses to create a design whose author cannot be
// resolved, and every author-carrying path preserves the author across
// export/import. So no new UNDETERMINED design can be minted; the set is
// exactly "designs stored before authorship capture shipped" and only ever
// gets smaller. Fail-open on a closed, shrinking, individually-visible set is
// a migration accommodation. Fail-open on an open set would be a bypass — and
// if the closure property is ever broken, this decision must be revisited,
// which is why the plugins carry a test that enumerates the creation surfaces.
//
// UNDETERMINED is never silent: Reason names the condition explicitly and
// differs from the MISMATCH text, so an operator can tell the two apart from
// the message alone.
func Evaluate(ev Evidence) Result {
	if !ev.ApprovedDesignExists {
		return Result{
			Outcome: OutcomeNotApplicable,
			Allow:   true,
			Reason:  "no approved design governs task " + ev.TaskID + "; design authorship does not apply to this claim",
		}
	}

	author := strings.TrimSpace(ev.DesignAuthor)
	claimant := strings.TrimSpace(ev.Claimant)

	if claimant == "" {
		return Result{
			Outcome: OutcomeMismatch,
			Allow:   false,
			Reason: "task " + ev.TaskID + ": the claiming agent's identity is empty, so design authorship cannot be verified. " +
				"This is a caller defect rather than a historical gap — every claim surface requires an agent id — and it is refused rather than admitted.",
		}
	}

	if author == "" {
		return Result{
			Outcome: OutcomeUndetermined,
			Allow:   true,
			Reason: "task " + ev.TaskID + ": the approved design records NO author, so authorship continuity could not be evaluated (UNDETERMINED, not a mismatch). " +
				"This design predates authorship capture; the evidence was never recorded and cannot be reconstructed. " +
				"The claim by " + claimant + " is ALLOWED so pre-existing work is not permanently blocked. " +
				"Designs stored from now on always record an author, so this cannot recur for new work.",
		}
	}

	if author == claimant {
		return Result{
			Outcome: OutcomeMatch,
			Allow:   true,
			Reason:  "task " + ev.TaskID + ": claimant " + claimant + " authored the approved design",
		}
	}

	waiverActor := strings.TrimSpace(ev.WaiverActor)
	waiverReason := strings.TrimSpace(ev.WaiverReason)
	if waiverActor != "" && waiverReason != "" {
		return Result{
			Outcome: OutcomeWaived,
			Allow:   true,
			Reason: "task " + ev.TaskID + ": claimant " + claimant + " is not the design author (" + author + "), " +
				"but an audited handoff by " + waiverActor + " permits it: " + waiverReason,
		}
	}

	return Result{
		Outcome: OutcomeMismatch,
		Allow:   false,
		Reason: "task " + ev.TaskID + ": the approved design was authored by " + author + " but " + claimant + " is claiming the implementation work. " +
			"The design document is a context primer — its value is the understanding the AUTHOR built while writing and defending it, " +
			"so implementation by a different agent discards exactly what the design stage produced. " +
			"Either let " + author + " implement it, or record an audited handoff (design_cleared_by + design_cleared_reason) naming who is taking over and why.",
	}
}
