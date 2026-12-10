package taskpolicy

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/sdlc-contract/authorship"
)

// conformanceDesignReader turns a conformance Case's Evidence back into the
// store shape weft-local reads from, so the shared table exercises THIS
// plugin's real evidence-gathering path rather than re-testing the pure
// contract function (which sdlc-contract already covers).
//
// This is the load-bearing detail of the whole conformance idea: if a plugin's
// test called authorship.Evaluate directly it would prove nothing about that
// plugin — it would prove the contract agrees with itself.
type conformanceDesignReader struct {
	design *model.Design
	err    error
}

func (r conformanceDesignReader) GetDesignByTaskID(context.Context, string) (*model.Design, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.design == nil {
		return nil, model.ErrNotFound
	}
	return r.design, nil
}

// conformanceT adapts *testing.T to the contract's ConformanceT.
//
// It is the only per-plugin boilerplate the shared driver requires. Small as it
// is, it is exercised rather than trusted: RunConformance's own tests drive a
// fake ConformanceT and assert Errorf/Fatalf actually fire, and the caller
// below asserts the returned verdict map has exactly len(CaseIDs()) entries —
// an adapter that swallowed a subtest would produce a short map.
type conformanceT struct{ t *testing.T }

func (a conformanceT) Helper() { a.t.Helper() }

func (a conformanceT) Run(name string, f func(authorship.ConformanceT)) bool {
	return a.t.Run(name, func(st *testing.T) { f(conformanceT{t: st}) })
}

func (a conformanceT) Errorf(format string, args ...any) { a.t.Errorf(format, args...) }
func (a conformanceT) Fatalf(format string, args ...any) { a.t.Fatalf(format, args...) }

// TestWeftLocalPassesAuthorshipConformanceSuite runs the CROSS-PLUGIN table
// from sdlc-contract against weft-local's implementation.
//
// The cloud plugin runs this same table against its own. A plugin that
// disagrees with the table fails here, which is the only thing that actually
// forces the two enforcements to stay aligned — the previous drift
// (weft-local gating admission from process state while cloud enforced a
// needs-design origin from status history) happened precisely because nothing
// made them agree.
//
// THE LOOP IS NOT HERE ON PURPOSE. authorship.RunConformance owns the
// iteration, so this plugin cannot run a subset of the table: there is no loop
// to trim and no local coverage guard to delete. Trimming the executed set now
// requires editing the shared, VENDORED contract, which surfaces in both
// repositories' diffs instead of in one plugin's test file. The previous
// hand-rolled version had the right shape but was held in place by review
// attention alone.
func TestWeftLocalPassesAuthorshipConformanceSuite(t *testing.T) {
	ctx := context.Background()

	verdicts := authorship.RunConformance(conformanceT{t: t}, func(ev authorship.Evidence) authorship.Result {
		// Turn the case's Evidence back into the store shape weft-local reads
		// from, so the shared table exercises THIS plugin's real
		// evidence-gathering path. A plugin test that called
		// authorship.Evaluate directly would prove nothing about the plugin —
		// it would prove the contract agrees with itself.
		reader := conformanceDesignReader{}
		if ev.ApprovedDesignExists {
			reader.design = &model.Design{
				ID:     "design-" + ev.TaskID,
				TaskID: ev.TaskID,
				Status: string(model.DesignStatusApproved),
				Author: ev.DesignAuthor,
			}
		}

		task := &model.Task{ID: ev.TaskID}
		waiver := AuthorshipWaiver{Actor: ev.WaiverActor, Reason: ev.WaiverReason}

		result, err := EvaluateDesignAuthorship(ctx, task, ev.Claimant, reader, waiver)
		if err != nil {
			t.Fatalf("EvaluateDesignAuthorship returned an error for a well-formed store: %v", err)
		}

		// The enforcement entry point must agree with the classification. A
		// plugin whose Evaluate and Require disagree would report one thing to
		// an operator and do another. Checked here, inside the evaluator, so it
		// runs for every case the driver chooses to run.
		enforceErr := RequireDesignAuthorIsClaimant(ctx, task, ev.Claimant, reader, waiver)
		if result.Allow && enforceErr != nil {
			t.Errorf("RequireDesignAuthorIsClaimant refused a permitted case %s: %v", ev.TaskID, enforceErr)
		}
		if !result.Allow {
			if enforceErr == nil {
				t.Errorf("RequireDesignAuthorIsClaimant admitted case %s, which the contract refuses", ev.TaskID)
			} else if !errors.Is(enforceErr, model.ErrInvalid) {
				t.Errorf("refusal does not wrap model.ErrInvalid, so callers using errors.Is will misclassify it: %v", enforceErr)
			}
		}
		return result
	})

	// A short map is how a swallowed subtest or a degraded adapter would show
	// up. The driver already names any case it failed to execute; this asserts
	// the same property from the CALLER's side, where an adapter bug lives.
	if len(verdicts) != len(authorship.CaseIDs()) {
		t.Fatalf("weft-local produced %d verdicts for %d conformance cases", len(verdicts), len(authorship.CaseIDs()))
	}

	// The per-ID verdict map is what turns two green suites into a PARITY
	// claim. Diffing weft-local's verdicts against the CANONICAL table verdicts
	// proves this plugin's substrate reaches the decision the table specifies,
	// per case, rather than merely "not failing". The cloud plugin diffs against
	// the same canonical map, which is what makes parity a property instead of a
	// coincidence — no single test can observe both plugins, so neither is
	// compared to the other directly.
	if diffs := authorship.DiffVerdicts(verdicts, authorship.ExpectedVerdicts()); len(diffs) != 0 {
		t.Fatalf("weft-local diverges from the contract reference verdicts:\n  %s", strings.Join(diffs, "\n  "))
	}
}

// TestDesignAuthorshipFailsClosedOnBrokenStore pins the boundary the contract
// package explicitly refuses to own. A missing or erroring store is NOT the
// same as "authorship was never recorded": the first is transient and may hide
// real evidence, the second is permanent and provably unrecoverable. The first
// must refuse; the second is allowed.
//
// approvedDesignIfRequired shipped the fail-open version of this once and had
// to be fixed; this test exists so that does not recur here.
func TestDesignAuthorshipFailsClosedOnBrokenStore(t *testing.T) {
	ctx := context.Background()
	task := &model.Task{ID: "T-broken"}

	t.Run("nil store refuses", func(t *testing.T) {
		err := RequireDesignAuthorIsClaimant(ctx, task, "agent-a", nil, AuthorshipWaiver{})
		if err == nil {
			t.Fatal("nil design store was admitted; a wiring mistake would silently disable authorship enforcement")
		}
		if !errors.Is(err, model.ErrInvalid) {
			t.Errorf("error does not wrap model.ErrInvalid: %v", err)
		}
	})

	t.Run("read error refuses", func(t *testing.T) {
		reader := conformanceDesignReader{err: errors.New("database is locked")}
		err := RequireDesignAuthorIsClaimant(ctx, task, "agent-a", reader, AuthorshipWaiver{})
		if err == nil {
			t.Fatal("a failing design read was admitted; unreadable evidence must not be treated as absent evidence")
		}
	})

	t.Run("read error is not reported as UNDETERMINED", func(t *testing.T) {
		reader := conformanceDesignReader{err: errors.New("database is locked")}
		_, err := EvaluateDesignAuthorship(ctx, task, "agent-a", reader, AuthorshipWaiver{})
		if err == nil {
			t.Fatal("a failing read produced a verdict instead of an error; that is how a broken store becomes a silent bypass")
		}
	})
}

// TestUnapprovedDesignIsNotApplicable pins that this policy does not
// double-gate the separate "is an approved design required" question. A design
// that exists but is still in draft belongs to approved_design_if_required; if
// this policy also refused, one missing approval would surface as two
// unrelated errors and an operator would fix the wrong one.
func TestUnapprovedDesignIsNotApplicable(t *testing.T) {
	ctx := context.Background()
	reader := conformanceDesignReader{design: &model.Design{
		ID: "d1", TaskID: "T-draft",
		Status: string(model.DesignStatusDraft),
		Author: "agent-a",
	}}

	result, err := EvaluateDesignAuthorship(ctx, &model.Task{ID: "T-draft"}, "agent-b", reader, AuthorshipWaiver{})
	if err != nil {
		t.Fatalf("EvaluateDesignAuthorship: %v", err)
	}
	if result.Outcome != authorship.OutcomeNotApplicable {
		t.Fatalf("Outcome = %q, want %q for a design that is not approved", result.Outcome, authorship.OutcomeNotApplicable)
	}
}
