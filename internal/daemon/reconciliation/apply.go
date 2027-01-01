package reconciliation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"unicode"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/plugin"
)

type Outcome struct {
	Subject      *entity.Ref            `json:"subject,omitempty"`
	ItemIndex    *int                   `json:"item_index,omitempty"`
	Status       reconcile.ActionStatus `json:"status"`
	Reason       string                 `json:"reason"`
	RunID        string                 `json:"run_id,omitempty"`
	AdmissionKey string                 `json:"admission_key,omitempty"`
	Diagnostic   string                 `json:"diagnostic,omitempty"`
}
type Result struct {
	*reconcile.Report
	Actions *[]Outcome `json:"actions,omitempty"`
}
type Submit func(context.Context, dispatch.DispatchInput) (dispatch.DispatchOutcome, error)

type owner struct {
	q         *Inquiry
	submit    Submit
	plan      daemonproto.ReconcileActionsResult
	id        reconcile.Identity
	rows      []Outcome
	decisions map[entity.Ref]daemonproto.SubjectDecision
	settled   map[entity.Ref]bool
	verify    func(context.Context, dispatch.DispatchOutcome) error
}

func mismatch() error {
	return &reconcile.Refusal{Reason: "snapshot_mismatch", Diagnostic: "refresh the inquiry before applying"}
}

func (q *Inquiry) Apply(ctx context.Context, r *reconcile.Report, submit Submit) (*Result, error) {
	p := daemonproto.ReconcileActionsParams{Identity: q.snapshot.Identity, Target: r.Target, Next: r.Next, ObserveOnly: true}
	plan, err := q.Route.Actions(ctx, p)
	if err != nil {
		return nil, err
	}
	hasCandidates := false
	for _, d := range plan.Members {
		if d.Kind == "" {
			continue
		}
		hasCandidates = true
		if q.Resolver == nil {
			return nil, mismatch()
		}
		resolved, err := q.Resolver.Resolve(d.ProcessName)
		if err != nil || fmt.Sprintf("%x", sha256.Sum256(resolved.RawYAML)) != d.Workflow {
			return nil, mismatch()
		}
	}
	// Act skips its preflight hook for an empty candidate set.
	if !hasCandidates {
		fresh, err := q.Route.Actions(ctx, p)
		if err != nil {
			return nil, err
		}
		if !reflect.DeepEqual(plan, fresh) {
			return nil, mismatch()
		}
	}
	return q.applyPlan(ctx, r, plan, submit, q.verifyCompletion)
}

func (q *Inquiry) applyPlan(ctx context.Context, r *reconcile.Report, plan daemonproto.ReconcileActionsResult, submit Submit, verify func(context.Context, dispatch.DispatchOutcome) error) (*Result, error) {
	// Hash only owner evidence. Display order, target and advice are not occurrence identity.
	raw, err := json.Marshal([]any{plan.Revision, plan.Scope, plan.Members})
	if err != nil {
		return nil, err
	}
	o := &owner{
		q: q, submit: submit, plan: plan, id: plan.Identity, verify: verify,
		rows: []Outcome{}, decisions: map[entity.Ref]daemonproto.SubjectDecision{},
		settled: map[entity.Ref]bool{},
	}
	o.id.Revision = fmt.Sprintf("%x", sha256.Sum256(raw))
	work := *r
	work.Items = nil
	expand := func(item reconcile.Item, index *int) {
		for _, d := range plan.Members {
			o.decisions[d.Subject] = d
			row := Outcome{Subject: &d.Subject, ItemIndex: index, Reason: d.Reason}
			member := item
			if d.Kind != "" {
				member.Action = &reconcile.Action{Subject: d.Subject, Kind: d.Kind, RequiredAuthority: d.Authority}
			}
			work.Items = append(work.Items, member)
			o.rows = append(o.rows, row)
		}
	}
	matched := false
	ordinal := 0
	for i, item := range r.Items {
		if b := plan.Origin; b != nil && item.Source == "gate" && item.Gate == b.Gate && item.BindingIndex == *b.Binding && item.Kind == "violation" {
			ordinal++
			if ordinal-1 == *b.Violation {
				matched = true
				expand(item, &i)
				continue
			}
		}
		work.Items = append(work.Items, item)
		o.rows = append(o.rows, Outcome{ItemIndex: &i})
	}
	if plan.Origin == nil {
		expand(reconcile.Item{}, nil)
	} else if !matched || len(plan.Members) == 0 {
		return nil, mismatch()
	}
	result, err := reconcile.Act(ctx, reconcile.ActionRequest{Act: true}, o.id, &work, o)
	if result.Report == nil {
		return nil, err
	}
	var refusal *reconcile.Refusal
	if errors.As(err, &refusal) && refusal.Reason == "access_denied" {
		return nil, err
	}
	for i, a := range result.Outcomes {
		row := &o.rows[i]
		row.Status = a.Status
		row.AdmissionKey = a.AdmissionKey
		if row.Reason == "" {
			row.Reason = a.Reason
		}
		if row.Reason == "" {
			row.Reason = string(a.Status)
		}
	}
	return &Result{Report: r, Actions: &o.rows}, err
}

func (o *owner) Preflight(ctx context.Context, batch []reconcile.Candidate) (reconcile.Identity, error) {
	fresh, err := o.q.Route.Actions(ctx, o.plan.ReconcileActionsParams)
	if err != nil {
		return reconcile.Identity{}, err
	}
	if !reflect.DeepEqual(fresh, o.plan) {
		return reconcile.Identity{}, mismatch()
	}
	for _, c := range batch {
		d, ok := o.decisions[c.Action.Subject]
		if !ok || d.Kind != c.Action.Kind || o.submit == nil {
			return reconcile.Identity{}, mismatch()
		}
	}
	return o.id, nil
}

// Only settled siblings can leave the roster during synchronous execution.
func (o *owner) check(ctx context.Context) error {
	p := o.plan.ReconcileActionsParams
	if len(o.settled) > 0 {
		s, err := o.q.Route.Snapshot(ctx, p.Entity)
		if err != nil {
			return err
		}
		if s.DefinitionSHA256 != p.DefinitionSHA256 || p.Next == nil || s.Current != p.Next.From {
			return mismatch()
		}
		p.Identity = s.Identity
	}
	live, err := o.q.Route.Actions(ctx, p)
	if err != nil {
		return err
	}
	if live.Actor != o.plan.Actor || live.Scope != o.plan.Scope || live.Shared != o.plan.Shared || !reflect.DeepEqual(live.Origin, o.plan.Origin) {
		return mismatch()
	}
	n := 0
	for _, d := range live.Members {
		if o.settled[d.Subject] {
			continue
		}
		// An earlier sibling can unblock a skipped member. Its original
		// decision stands until the next inquiry.
		before, ok := o.decisions[d.Subject]
		if !ok || (before.Kind != "" && before != d) {
			return mismatch()
		}
		n++
	}
	if n != len(o.decisions)-len(o.settled) {
		return mismatch()
	}
	return nil
}

func (q *Inquiry) verifyCompletion(ctx context.Context, out dispatch.DispatchOutcome) error {
	source := q.Source
	resolved, err := adhocstate.Resolve(ctx, source.Inputs, source.Root)
	if err != nil {
		return err
	}
	store := Source{Root: resolved.StoreRoot}
	ev, err := adhoclease.ReadCompletedResult(ctx, store.JournalPath(), resolved.SourceRoot, out.RunID)
	if err != nil {
		return err
	}
	if ev.OwnerScope == nil || ev.OwnerScope.TaskRef != out.TaskID || ev.OwnerScope.Audience != q.Owner || ev.RunID != out.RunID {
		return mismatch()
	}
	layout, err := source.Inputs.Layout()
	if err != nil {
		return err
	}
	terminal, err := dispatch.ReadRunOutcome(layout, resolved.StoreRoot, resolved.SourceRoot, out.RunID, func(*os.File) (bool, error) { return true, nil })
	if err != nil {
		return err
	}
	if terminal == nil || terminal.Code != 0 || terminal.Outcome != "completed" ||
		terminal.Provider != "confirmed" || terminal.Kind != executor.TerminalReportComplete || terminal.Enqueue == "failed" {
		return errors.New("completion unconfirmed")
	}
	return nil
}

// Dispatch joins the submission error with cleanup errors. A replay with a
// failed cleanup must stop the batch even when the old run succeeded.
func onlyErrors(err error, accept func(error) bool) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if !onlyErrors(cause, accept) {
				return false
			}
		}
		return true
	}
	return accept(err)
}

// A workspace provision failure is joined to the handled run error. The
// ordinary foreground classifier conservatively calls this infrastructure.
// Continue only when the runner acknowledged failure and no cleanup failed.
func provisionFailed(out dispatch.DispatchOutcome, err error) bool {
	if out.Observation == nil || out.Observation.Terminal.Kind != executor.TerminalReportFail {
		return false
	}
	var failure *executor.WorkspaceProvisionError
	return errors.As(err, &failure) && onlyErrors(err, func(e error) bool {
		switch e.(type) {
		case *executor.WorkspaceProvisionError, *executor.HandledRunError:
			return true
		}
		return false
	})
}

func (o *owner) Admit(ctx context.Context, c reconcile.Candidate) (reconcile.ActionReceipt, error) {
	var zero reconcile.ActionReceipt
	d := o.decisions[c.Action.Subject]
	if err := o.check(ctx); err != nil {
		return zero, err
	}
	input := dispatch.DispatchInput{
		Placement:    "adhoc",
		EnqueueInput: dispatch.EnqueueInput{TaskID: d.Subject.ID, Root: o.q.Source.Root, AdmissionKey: c.AdmissionKey},
		Reconcile: &daemonproto.ReconcileCondition{
			Actor: o.plan.Actor, Identity: c.Identity, Origin: *o.plan.Origin, Edge: c.Edge,
			Scope: o.plan.Scope, Evidence: d.Evidence, Workflow: d.Workflow,
		},
		CheckReconcile: o.check,
	}
	out, err := o.submit(ctx, input)
	row := &o.rows[c.Index]
	row.RunID = out.RunID
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	var pe *transport.ProtocolError
	if errors.As(err, &pe) && (pe.Code == transport.ProtocolCodeUnauthorized || pe.Code == transport.ProtocolCodeForbidden) {
		return zero, &reconcile.Refusal{Reason: "access_denied", Diagnostic: "check dispatch access", Cause: err}
	}
	var refusal *reconcile.Refusal
	if errors.As(err, &refusal) || errors.Is(err, dispatch.ErrAdmissionUnconfirmed) ||
		errors.Is(err, admissionstore.ErrConflict) || plugin.IsDaemonRestartRequired(err) ||
		errors.Is(err, dispatch.ErrReconcileChanged) {
		row.Diagnostic = "Check admission evidence and refresh the inquiry before retrying"
		return zero, err
	}
	replay := errors.Is(err, dispatch.ErrDispatchReplay)
	if replay && !onlyErrors(err, func(e error) bool { return e == dispatch.ErrDispatchReplay }) {
		row.Diagnostic = "Could not confirm replay, inspect the existing admission"
		return zero, err
	}
	kind, code := dispatch.ClassifyOutcome(out, err)
	if replay || err == nil && code == 0 && kind == "completed" {
		if out.Placement != "adhoc" || out.AdmissionKey != c.AdmissionKey || out.TaskID != d.Subject.ID || out.RunID == "" {
			return zero, mismatch()
		}
		if e := o.verify(ctx, out); e != nil {
			row.Diagnostic = "Inspect the existing run before retrying"
			return zero, e
		}
		row.Reason = "dispatched"
		if replay {
			row.Reason = "already_performed"
		} else {
			o.settled[d.Subject] = true
		}
		return reconcile.ActionReceipt{AdmissionKey: c.AdmissionKey, AuditRef: out.RunID, Replay: replay}, nil
	}
	row.Reason = kind
	if diag := dispatch.DiagnoseAdhoc(out, err); diag != nil {
		row.Reason = diag.ErrorKind
		row.Diagnostic = strings.Join(strings.Fields(diag.Message+" "+diag.Cause+" "+diag.NextStep), " ")
	}
	if row.Diagnostic == "" {
		row.Diagnostic = "Inspect the dispatch outcome"
	}
	row.Diagnostic = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, row.Diagnostic)
	if chars := []rune(row.Diagnostic); len(chars) > 512 {
		row.Diagnostic = string(chars[:512])
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return zero, err
	}
	uncertain := kind == "recovery_required" || kind == "delivery_unconfirmed"
	if out.Observation != nil && out.Observation.Terminal.Confirmed && !uncertain &&
		(kind != "infrastructure_error" || provisionFailed(out, err)) {
		o.settled[d.Subject] = true
	} else if _, refused := err.(*dispatch.PreparationRefusal); !refused || out.RunID != "" || uncertain {
		return zero, errors.Join(errors.New("inspect dispatch before retrying"), err)
	}
	return zero, &reconcile.IndividualFailure{Key: c.AdmissionKey, Reason: row.Reason}
}
