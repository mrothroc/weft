package authorship

// This file is the CONFORMANCE SUITE both SDLC plugins must pass.
//
// Why a shared case table rather than a shared test helper: this module is
// vendored by downstream consumers, and a helper that imported "testing" would pull
// test machinery and flag registration into a production build graph. Data
// crosses that boundary cleanly; a *testing.T does not. Each plugin writes a
// small loop over Cases() in its own suite.
//
// Why it exists at all: weft-local gates admission from process state while
// the cloud plugin enforces a needs-design origin from durable status
// history, and nothing made them agree — they had already drifted before
// anyone noticed. A shared table is what forces agreement, because a plugin
// cannot quietly implement a different policy without failing a case it is
// required to run.
//
// Cases are identified by stable IDs. A plugin's conformance test MUST assert
// that it executed every ID returned by Cases(), not merely that the cases it
// ran passed — otherwise a plugin could silently skip the inconvenient ones,
// which is the same class of defect as a skipped test reading as a passing
// test.

// Case is one conformance scenario: evidence in, expected decision out.
type Case struct {
	// ID is stable and referenced by conformance failures. Never renumber.
	ID string

	// Why states what property the case pins, so a future contributor who
	// breaks it learns the intent rather than just the expected value.
	Why string

	Evidence Evidence

	WantOutcome Outcome
	WantAllow   bool

	// WantReasonContains is a substring the operator-facing reason must
	// contain. It pins MESSAGE DISTINGUISHABILITY, which is a hard
	// requirement: an operator refused (or admitted) must be able to tell
	// UNDETERMINED apart from a genuine MISMATCH from the message alone.
	// A single opaque refusal covering two conditions is the defect family
	// this work exists to eliminate, so it is asserted, not assumed.
	WantReasonContains string
}

// Cases returns the canonical conformance table. The returned slice is a
// fresh copy on every call, so a caller that mutates it cannot corrupt
// another plugin's run.
func Cases() []Case {
	return []Case{
		{
			ID:  "no-approved-design",
			Why: "authorship must not double-gate the separate 'is a design required' question; one missing design must not yield two unrelated refusals",
			Evidence: Evidence{
				TaskID:               "T-noapproved",
				ApprovedDesignExists: false,
				Claimant:             "agent-b",
			},
			WantOutcome:        OutcomeNotApplicable,
			WantAllow:          true,
			WantReasonContains: "does not apply",
		},
		{
			ID:  "author-claims-own-design",
			Why: "the common path under claim continuity: the author implements what the author designed",
			Evidence: Evidence{
				TaskID:               "T-match",
				ApprovedDesignExists: true,
				DesignAuthor:         "agent-a",
				Claimant:             "agent-a",
			},
			WantOutcome:        OutcomeMatch,
			WantAllow:          true,
			WantReasonContains: "authored the approved design",
		},
		{
			ID:  "author-match-is-whitespace-insensitive",
			Why: "identities arrive from different transports; a stray space must not read as a different agent and refuse legitimate work",
			Evidence: Evidence{
				TaskID:               "T-trim",
				ApprovedDesignExists: true,
				DesignAuthor:         "  agent-a  ",
				Claimant:             "agent-a",
			},
			WantOutcome: OutcomeMatch,
			WantAllow:   true,
		},
		{
			ID:  "different-agent-claims-without-waiver",
			Why: "THE violation ADR 0001 exists to refuse: design-then-delegate to a fresh implementer",
			Evidence: Evidence{
				TaskID:               "T-mismatch",
				ApprovedDesignExists: true,
				DesignAuthor:         "agent-a",
				Claimant:             "agent-b",
			},
			WantOutcome:        OutcomeMismatch,
			WantAllow:          false,
			WantReasonContains: "authored by agent-a but agent-b is claiming",
		},
		{
			ID:  "author-never-recorded-is-undetermined-not-mismatch",
			Why: "an absent author is evidence that was never capturable; reading it as a violation blocks pre-cutover work forever and is indistinguishable from a real breach",
			Evidence: Evidence{
				TaskID:               "T-undetermined",
				ApprovedDesignExists: true,
				DesignAuthor:         "",
				Claimant:             "agent-b",
			},
			WantOutcome:        OutcomeUndetermined,
			WantAllow:          true,
			WantReasonContains: "records NO author",
		},
		{
			ID:  "undetermined-message-differs-from-mismatch",
			Why: "UNDETERMINED must be visible and separable from MISMATCH by message alone, even though both involve a non-authoring claimant",
			Evidence: Evidence{
				TaskID:               "T-undetermined-msg",
				ApprovedDesignExists: true,
				DesignAuthor:         "   ",
				Claimant:             "agent-b",
			},
			WantOutcome:        OutcomeUndetermined,
			WantAllow:          true,
			WantReasonContains: "UNDETERMINED, not a mismatch",
		},
		{
			ID:  "audited-waiver-permits-handoff",
			Why: "a genuine handoff (author crashed, timed out, reassigned) is legitimate — but only as an AUDITED waiver, never a silent re-claim",
			Evidence: Evidence{
				TaskID:               "T-waived",
				ApprovedDesignExists: true,
				DesignAuthor:         "agent-a",
				Claimant:             "agent-b",
				WaiverActor:          "operator-michael",
				WaiverReason:         "agent-a timed out after 3 retries",
			},
			WantOutcome:        OutcomeWaived,
			WantAllow:          true,
			WantReasonContains: "audited handoff by operator-michael",
		},
		{
			ID:  "waiver-actor-without-reason-is-not-a-waiver",
			Why: "an actor with no reason is a rubber stamp, not an audit record; accepting it would make the waiver path a one-field bypass",
			Evidence: Evidence{
				TaskID:               "T-waiver-noreason",
				ApprovedDesignExists: true,
				DesignAuthor:         "agent-a",
				Claimant:             "agent-b",
				WaiverActor:          "operator-michael",
			},
			WantOutcome: OutcomeMismatch,
			WantAllow:   false,
		},
		{
			ID:  "waiver-reason-without-actor-is-not-a-waiver",
			Why: "a reason with nobody accountable for it is not an audit record either; both halves are required",
			Evidence: Evidence{
				TaskID:               "T-waiver-noactor",
				ApprovedDesignExists: true,
				DesignAuthor:         "agent-a",
				Claimant:             "agent-b",
				WaiverReason:         "taking over",
			},
			WantOutcome: OutcomeMismatch,
			WantAllow:   false,
		},
		{
			ID:  "waiver-does-not-launder-an-unrecorded-author",
			Why: "a waiver cannot excuse a handoff from an author nobody recorded; consuming one here would make the audit trail claim more than it knows",
			Evidence: Evidence{
				TaskID:               "T-waiver-noauthor",
				ApprovedDesignExists: true,
				DesignAuthor:         "",
				Claimant:             "agent-b",
				WaiverActor:          "operator-michael",
				WaiverReason:         "taking over",
			},
			WantOutcome:        OutcomeUndetermined,
			WantAllow:          true,
			WantReasonContains: "records NO author",
		},
		{
			ID:  "empty-claimant-fails-closed",
			Why: "an empty claimant is a live caller defect, not an uncapturable historical gap, so the inability-to-evaluate-is-not-a-PASS principle applies in full and it is refused rather than admitted as UNDETERMINED",
			Evidence: Evidence{
				TaskID:               "T-noclaimant",
				ApprovedDesignExists: true,
				DesignAuthor:         "agent-a",
				Claimant:             "  ",
			},
			WantOutcome:        OutcomeMismatch,
			WantAllow:          false,
			WantReasonContains: "identity is empty",
		},
		{
			ID:  "completed-pre-cutover-work-is-not-retroactively-invalidated",
			Why: "ADR 0001 migration constraint: enforcement applies from a cutover point forward; a literal retroactive reading flags 100% of history and would block an already-deployed release",
			Evidence: Evidence{
				TaskID:               "T-legacy",
				ApprovedDesignExists: true,
				DesignAuthor:         "",
				Claimant:             "agent-legacy-implementer",
			},
			WantOutcome: OutcomeUndetermined,
			WantAllow:   true,
		},
	}
}

// CaseIDs returns every case ID in Cases(), for a conformance test to assert
// full coverage. Checking that the ID set was fully executed is the guard
// against a plugin silently skipping the cases it finds inconvenient.
func CaseIDs() []string {
	cases := Cases()
	ids := make([]string, 0, len(cases))
	for _, c := range cases {
		ids = append(ids, c.ID)
	}
	return ids
}
