package landqueue

import (
	"fmt"
	"io"

	wire "wefthq.dev/weft/core/plugin/daemonproto"
)

type Outcome string
type Reason string

const (
	AllLanded Outcome = "all-landed"
	Refused   Outcome = "refused"
	Stopped   Outcome = "stopped"
	Flagged   Outcome = "landed-with-flags"
	Empty     Outcome = "empty"
)

const (
	Invalid                 Reason = "invalid-queue"
	EmptyQueue              Reason = "empty-queue"
	Busy                    Reason = "queue-busy"
	ProviderUnavailable     Reason = "provider-unavailable"
	VerificationRed         Reason = "verification-red"
	VerificationUnavailable Reason = "verification-unavailable"
	ReadbackUnconfirmed     Reason = "readback-unconfirmed"
	TreeMismatch            Reason = "tree-mismatch"
	Interrupted             Reason = "interrupted"
	JournalUnavailable      Reason = "journal-unavailable"
)

// Admission and hold reasons. They are registered in the generated reason
// reference below and consumed by the admission policy and hold store.
const (
	MissingEngineEvidence Reason = "missing-engine-evidence"
	MissingReviewVerdict  Reason = "missing-review-verdict"
	ReviewNotApproved     Reason = "review-not-approved"
	Held                  Reason = "held"
)

var outcomes = []struct {
	outcome Outcome
	code    int
	meaning string
}{
	{AllLanded, 0, "A nonempty queue has a confirmed landing for every item and every named task has acknowledged land evidence, including status-neutral audits for accepted review stops."},
	{Refused, 3, "A definite refusal blocked the next update, including `held`, `target-moved`, `verification-red` and `rebase-conflict`. An earlier prefix may have landed."},
	{Stopped, 4, "Cancellation, an operational failure, uncertain effect or post-write check prevented completion of the queue. Preserve any known effects in the report."},
	{Flagged, 5, "Every item landed and at least one named task's completion or completion evidence remains flagged."},
	{Empty, 6, "The input queue contains no items. No landing was attempted."},
}

func (o Outcome) ExitCode() int {
	for _, row := range outcomes {
		if row.outcome == o {
			return row.code
		}
	}
	return 1
}

var reasons = []struct {
	group string
	codes []Reason
}{
	{"Input and provider selection", []Reason{Invalid, EmptyQueue, Busy, ProviderUnavailable}},
	{"Git preparation, update and cleanup", []Reason{
		Reason(wire.GitLandSourceUnavailable), Reason(wire.GitLandSourceMoved), Reason(wire.GitLandTargetUnavailable), Reason(wire.GitLandTargetMoved),
		Reason(wire.GitLandUnsupportedHistory), Reason(wire.GitLandRebaseConflict), Reason(wire.GitLandAlreadyOnTarget), Reason(wire.GitLandEmptyRebase),
		Reason(wire.GitLandFailed), Reason(wire.GitLandWriteUnconfirmed), ReadbackUnconfirmed, TreeMismatch, Reason(wire.GitLandCleanupUnconfirmed),
	}},
	{"Verification", []Reason{VerificationRed, VerificationUnavailable, Reason(wire.GitLandCandidateChanged)}},
	{"Admission and hold", []Reason{MissingEngineEvidence, MissingReviewVerdict, ReviewNotApproved, Held}},
	{"Completion flags and unnamed disposition", []Reason{"completion-refused", "completion-unconfirmed", "flag-audit-unconfirmed", "no-task-named"}},
	{"Orchestration stops", []Reason{Interrupted, JournalUnavailable}},
}

func WriteReference(w io.Writer, region string) error {
	switch region {
	case "land-exit-status":
		if _, err := fmt.Fprintln(w, "| Queue outcome | Exit | Meaning |\n| --- | ---: | --- |"); err != nil {
			return err
		}
		for _, row := range outcomes {
			if _, err := fmt.Fprintf(w, "| `%s` | %d | %s |\n", row.outcome, row.code, row.meaning); err != nil {
				return err
			}
		}
	case "land-reasons":
		if _, err := fmt.Fprintln(w, "| Slice | Approved reasons |\n| --- | --- |"); err != nil {
			return err
		}
		for _, group := range reasons {
			if _, err := fmt.Fprintf(w, "| %s |", group.group); err != nil {
				return err
			}
			for i, reason := range group.codes {
				if i > 0 {
					if _, err := fmt.Fprint(w, ","); err != nil {
						return err
					}
				}
				if _, err := fmt.Fprintf(w, " `%s`", reason); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintln(w, " |"); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unknown land reference %q", region)
	}
	return nil
}

type Failure struct {
	Outcome        Outcome `json:"outcome"`
	Reason         Reason  `json:"reason"`
	Detail         string  `json:"detail,omitempty"`
	ProviderCode   string  `json:"provider_code,omitempty"`
	ProviderReason string  `json:"provider_reason,omitempty"`
	NextStep       string  `json:"next_step"`
}

func fail(outcome Outcome, reason Reason, detail, next string) *Failure {
	return &Failure{Outcome: outcome, Reason: reason, Detail: detail, NextStep: next}
}

type ItemResult struct {
	Acceptance    *wire.LandAcceptance `json:"acceptance,omitempty"`
	Key           string               `json:"key"`
	State         string               `json:"state"`
	Reason        Reason               `json:"reason,omitempty"`
	VerifiedTree  string               `json:"verified_tree_oid,omitempty"`
	ObservedTree  string               `json:"observed_tree_oid,omitempty"`
	AppliedCommit string               `json:"applied_commit_oid,omitempty"`
	Failure       *Failure             `json:"failure,omitempty"`
	Cleanup       *Failure             `json:"cleanup_failure,omitempty"`
	Released      bool                 `json:"released,omitempty"`
	Settlement    *Settlement          `json:"settlement,omitempty"`
}

type Report struct {
	QueueID              string       `json:"queue_id"`
	Outcome              Outcome      `json:"outcome"`
	Exit                 int          `json:"exit_code"`
	Reason               Reason       `json:"reason,omitempty"`
	NextStep             string       `json:"next_step,omitempty"`
	BlockingItem         string       `json:"blocking_item,omitempty"`
	Failure              *Failure     `json:"failure,omitempty"`
	Items                []ItemResult `json:"items"`
	GitProvider          string       `json:"git_provider,omitempty"`
	VerificationProvider string       `json:"verification_provider,omitempty"`
}

func (r *Report) Finish(outcome Outcome, f *Failure) {
	if f != nil {
		outcome = f.Outcome
		r.Reason, r.NextStep, r.Failure = f.Reason, f.NextStep, f
	}
	r.Outcome, r.Exit = outcome, outcome.ExitCode()
}

func (r Report) ExitCode() int { return r.Outcome.ExitCode() }
func (r Report) Error() string {
	if r.Reason != "" {
		return fmt.Sprintf("land %s: %s", r.Outcome, r.Reason)
	}
	return fmt.Sprintf("land %s", r.Outcome)
}
