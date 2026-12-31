package reconcile

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/result"
)

type ActionKind string

const Dispatch ActionKind = "dispatch"

// Action is an owner declaration for one finding. The subject can differ
// from the observed entity. Neither advice nor caller input supplies it.
type Action struct {
	Kind              ActionKind
	Subject           entity.Ref
	RequiredAuthority result.Authority
}

type ActionRequest struct{ Act bool }

// Candidate carries only typed routing and occurrence data. Index locates
// the finding in the complete report and is independent of admission identity.
type Candidate struct {
	Identity
	Target, Current     string
	Edge                Edge
	Index               int
	Source, Gate, RunID string
	BindingIndex        int
	Action              Action
	AdmissionKey        string
}

// ActionOwner is bound to one authenticated project, store and owner.
// Preflight must verify the whole batch against live evidence, declarations,
// bindings and permissions without effects, returning the fresh identity.
// Admit must fence those same checks at admission, durably deduplicate by
// key across calls and contenders, and confirm an audited outcome or fail.
// Both methods must preserve fatal refusals including restart requirements.
type ActionOwner interface {
	Preflight(context.Context, []Candidate) (Identity, error)
	Admit(context.Context, Candidate) (ActionReceipt, error)
}

// ActionReceipt confirms a successful effect or its verified prior success.
type ActionReceipt struct {
	AdmissionKey, AuditRef string
	Replay                 bool
}

type ActionStatus string

const (
	Performed    ActionStatus = "performed"
	Skipped      ActionStatus = "skipped"
	Failed       ActionStatus = "failed"
	NotAttempted ActionStatus = "not_attempted"
)

type ActionOutcome struct {
	Status       ActionStatus
	Reason       string
	AdmissionKey string
	Receipt      ActionReceipt
}

type ActionResult struct {
	Report   *Report
	Outcomes []ActionOutcome // In item order. Absent for dry runs and preflight refusals.
}

// Act considers a completed inquiry and its original snapshot. Only the
// trusted host may supply the report and owner. A zero request is read-only.
// On an admission error retain earlier receipts for authorized inspection.
func Act(ctx context.Context, req ActionRequest, id Identity, r *Report, owner ActionOwner) (ActionResult, error) {
	if !req.Act {
		return ActionResult{Report: r}, nil
	}
	if err := ctx.Err(); err != nil {
		return ActionResult{}, err
	}
	if r == nil || id.Entity != r.Entity || !validSubject(id.Entity) || strings.TrimSpace(id.Revision) == "" || strings.TrimSpace(id.DefinitionSHA256) == "" {
		return ActionResult{}, &Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the inquiry"}
	}
	out := ActionResult{Report: r, Outcomes: make([]ActionOutcome, len(r.Items))}
	var batch []Candidate
	for i, item := range r.Items {
		if reason := item.skipReason(); reason != "" {
			out.Outcomes[i] = ActionOutcome{Status: Skipped, Reason: reason}
			continue
		}
		c := Candidate{
			Identity: id, Target: r.Target, Current: r.Current,
			Index: i, Source: item.Source, RunID: item.RunID,
			Gate: item.Gate, BindingIndex: item.BindingIndex, Action: *item.Action,
		}
		if r.Next != nil {
			c.Edge = *r.Next
		}
		c.AdmissionKey = actionKey(id, c.Action)
		batch = append(batch, c)
		out.Outcomes[i] = ActionOutcome{Status: NotAttempted, AdmissionKey: c.AdmissionKey}
	}
	if len(batch) == 0 {
		return out, nil
	}
	if owner == nil {
		return ActionResult{}, &Refusal{Reason: "owner_unavailable", Diagnostic: "select an authorized action owner"}
	}
	fresh, err := owner.Preflight(ctx, slices.Clone(batch))
	if err != nil {
		return ActionResult{}, err
	}
	if fresh != id {
		return ActionResult{}, &Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the inquiry"}
	}
	return out, admit(ctx, owner, batch, out.Outcomes)
}

// IndividualFailure denotes a definite refusal or settled failure isolated to one occurrence.
// Wrapping or joining it with another error forfeits permission to continue.
type IndividualFailure struct{ Key, Reason string }

func (e *IndividualFailure) Error() string { return e.Reason }

func admit(ctx context.Context, owner ActionOwner, batch []Candidate, outcomes []ActionOutcome) error {
	var failures error
	seen := make(map[string]ActionReceipt)
	for _, c := range batch {
		if err := ctx.Err(); err != nil {
			return err
		}
		o := &outcomes[c.Index]
		if prior, ok := seen[c.AdmissionKey]; ok {
			o.Status, o.Reason, o.Receipt = Skipped, "duplicate", prior
			continue
		}
		receipt, err := owner.Admit(ctx, c)
		if err == nil && (receipt.AdmissionKey != c.AdmissionKey || strings.TrimSpace(receipt.AuditRef) == "") {
			err = errors.New("unconfirmed action receipt")
		}
		if err != nil {
			o.Status = Failed
			if f, ok := err.(*IndividualFailure); ok && f != nil && f.Key == c.AdmissionKey && strings.TrimSpace(f.Reason) != "" && ctx.Err() == nil {
				o.Reason = f.Reason
				seen[c.AdmissionKey] = ActionReceipt{}
				failures = errors.Join(failures, err)
				continue
			}
			return errors.Join(failures, err)
		}
		seen[c.AdmissionKey] = receipt
		o.Status, o.Receipt = Performed, receipt
		if receipt.Replay {
			o.Status, o.Reason = Skipped, "already_performed"
		}
	}
	return failures
}

func validSubject(ref entity.Ref) bool {
	return strings.TrimSpace(string(ref.Kind)) != "" && strings.TrimSpace(ref.ID) != ""
}

func (i Item) skipReason() string {
	switch {
	case i.Action == nil:
		return "no_action"
	case i.Action.Kind != Dispatch || !validSubject(i.Action.Subject):
		return "invalid_action"
	case i.Action.RequiredAuthority != result.AuthorityAgent:
		return "authority_required"
	case i.Reason == "invalid_remedy" || i.Remedy != nil && (!i.Remedy.Valid() || i.Remedy.RequiredAuthority != result.AuthorityAgent):
		return "conflicting_advice"
	case i.Kind == "not_evaluated" && i.Reason != "expensive":
		return "incomplete_observation"
	}
	return ""
}

// Length-prefix opaque fields so separators in identifiers are unambiguous.
// Display order and route are not new occurrences of the same operation.
func actionKey(id Identity, a Action) string {
	h := sha256.New()
	for _, v := range []string{string(id.Entity.Kind), id.Entity.ID, id.Revision, string(a.Kind), string(a.Subject.Kind), a.Subject.ID} {
		_, _ = fmt.Fprintf(h, "%d:%s", len(v), v) // hash.Hash.Write never returns an error.
	}
	return "reconcile:v1:" + hex.EncodeToString(h.Sum(nil))
}
