package service

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

type erroringDesignAuthorReader struct{ err error }

func (r erroringDesignAuthorReader) GetDesignByTaskID(context.Context, string) (*model.Design, error) {
	return nil, r.err
}

// TestEvaluateClaimAuthorshipFailsClosedOnEvidence pins the boundary between the
// two things observe mode is constantly confused for.
//
// Observe mode relaxes a successfully-EVALUATED VERDICT and nothing else
// (KB fd12fc07: inability to evaluate is not a PASS). A nil design reader is a
// MISCONFIGURATION and a read error is a transient outage; neither is evidence
// about authorship, so both must REFUSE in BOTH modes. Folding either into the
// contract's UNDETERMINED branch would be the worse bug of the two, because
// UNDETERMINED is permanently ALLOWED by design — every broken wiring would
// become a silent authorization bypass that reports a clean outcome.
//
// The fault is injected at the READER, not simulated at the verdict, because a
// simulated verdict cannot tell those two apart either.
func TestEvaluateClaimAuthorshipFailsClosedOnEvidence(t *testing.T) {
	readErr := errors.New("design store unavailable")

	faults := []struct {
		name    string
		reader  taskpolicy.DesignAuthorReader
		wantMsg string
	}{
		{name: "nil design reader", reader: nil, wantMsg: "design store is unavailable"},
		{name: "design read error", reader: erroringDesignAuthorReader{err: readErr}, wantMsg: "checking design authorship"},
	}

	for _, f := range faults {
		f := f
		for _, enforce := range []bool{false, true} {
			mode := "observe"
			if enforce {
				mode = "enforce"
			}
			t.Run(f.name+"/"+mode, func(t *testing.T) {
				deps := TaskServiceDeps{}
				if f.reader != nil {
					deps.Claim = ClaimPolicyPorts{DesignAuthors: f.reader}
				}
				var opts []TaskServiceOption
				if enforce {
					opts = append(opts, WithClaimAuthorshipEnforcement())
				}
				svc := NewTaskService(deps, opts...)

				res, err := svc.evaluateClaimAuthorship(
					context.Background(),
					&model.Task{ID: "t-failclosed"},
					"agent-b",
					// A well-formed waiver is deliberately supplied: a waiver
					// excuses a KNOWN authorship mismatch, never an unreadable
					// store. If it could, the escape hatch would double as a
					// bypass for every misconfiguration.
					ClaimWaiver{Actor: "operator", Reason: "taking over"},
				)
				if err == nil {
					t.Fatal("evidence failure was not refused")
				}
				if res.Allow {
					t.Error("evidence failure returned Allow=true")
				}
				if res.Outcome == "UNDETERMINED" {
					t.Errorf("evidence failure was misreported as UNDETERMINED, which is permanently ALLOWED: %+v", res)
				}
				if !strings.Contains(err.Error(), f.wantMsg) {
					t.Errorf("error %q does not explain the evidence failure (want %q)", err, f.wantMsg)
				}
			})
		}
	}
}
