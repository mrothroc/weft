package service

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// continuationParticipant borrows the resolver's transaction. It never
// settles the answer or publishes work on its own.
type continuationParticipant struct{ grant sqlite.Continuation }

func (p *continuationParticipant) Prepared(_ context.Context, _ storage.Store, i RunIntent) error {
	src := p.grant.Plan.Source
	if i.RequestID != p.grant.RequestID || i.Fingerprint != src.Fingerprint || i.TaskID != src.TaskID || i.Actor != humanActor {
		return model.ErrConflict
	}
	return nil
}
func (p *continuationParticipant) Finalized(ctx context.Context, tx storage.Store, f RunFinal) error {
	if err := p.Prepared(ctx, tx, f.RunIntent); err != nil {
		return err
	}
	if f.Claim != humanActor {
		return model.ErrConflict
	}
	p.grant.Stamp = f.TaskStamp
	p.grant.Claim = f.Claim
	p.grant.AnswerDigest = f.AnswerReference
	return sqlite.SaveContinuation(ctx, tx, p.grant)
}

func (s HumanDecisions) Continue(ctx context.Context, p daemonproto.RunContinuationParams, option, note, role string) (daemonproto.RunContinuationResult, error) {
	result := daemonproto.RunContinuationResult{ContinuationIdentity: p.ContinuationIdentity}
	root, err := filepath.EvalSymlinks(s.Runs.Root)
	if err != nil || p.Scope != root || p.Actor != humanActor {
		return result, model.ErrInvalid
	}
	if p.Binding != nil {
		return s.bindContinuation(ctx, p, result)
	}
	d, err := s.snapshot(ctx, p.RequestID)
	if err != nil {
		return result, err
	}
	m := d.verified.Metadata
	raw, ok := m[executor.ParkEvidenceKey]
	if !ok || option == "record" {
		result.Terminal = "unavailable"
		return result, nil
	}
	if d.request.State != "pending" {
		result.Terminal = "answered"
		return result, nil
	}
	if role != model.DecidedByHuman || !slices.ContainsFunc(d.request.Options, func(o model.HumanDecisionOption) bool { return o.Key == option && o.Effect == "redirected" }) {
		return result, model.ErrInvalid
	}
	evidence, err := executor.ParseParkEvidence(raw)
	if err != nil || evidence.RunID != d.request.RunID || d.binding.Intent == nil {
		return result, model.ErrConflict
	}
	var store string
	err = storage.ReadTx(ctx, s.Store, func(tx storage.Store) error { var e error; store, e = sqlite.AdhocStoreID(ctx, tx); return e })
	if err != nil {
		return result, err
	}
	src := daemonproto.ContinuationSource{Owner: "weft-local", Store: store, TaskID: d.request.TaskID, Fingerprint: d.binding.Fingerprint, Evidence: evidence, Branch: m["lease_branch"], Head: m["lease_head"], Origin: m["origin_stage"], Cursor: m["workflow_state"]}
	if p.Operation == "inspect" {
		result.Source = &src
		result.Placements = []string{"adhoc", "pool"}
		return result, nil
	}
	if p.Plan == nil || p.Plan.Source != src {
		return result, model.ErrConflict
	}
	plan, _, _, err := dispatch.PlanContinuation(ctx, root, src, p.Plan.Placement)
	if err != nil {
		return result, err
	}
	if plan != *p.Plan {
		return result, model.ErrConflict
	}
	auth := daemonproto.ContinuationAuthorization{Reference: uuid.NewString(), Revision: 1, Predecessor: evidence.RunID, PlanDigest: p.PlanDigest}
	participant := &continuationParticipant{grant: sqlite.Continuation{Authorization: auth, Plan: plan, RequestID: p.RequestID}}
	s.Runs.Participant = participant
	saved, err := s.AnswerHumanDecision(ctx, p.RequestID, option, note, role)
	if err != nil {
		return result, err
	}
	if participant.grant.Stamp == "" {
		return result, conflictRun(*saved)
	}
	result.Authorization = &auth
	result.Receipt, err = json.Marshal(saved)
	return result, err
}

func (s HumanDecisions) bindContinuation(ctx context.Context, p daemonproto.RunContinuationParams, result daemonproto.RunContinuationResult) (daemonproto.RunContinuationResult, error) {
	b := *p.Binding
	var grant *sqlite.Continuation
	err := storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
		var e error
		grant, e = sqlite.ReadContinuation(ctx, tx, p.RequestID, "")
		return e
	})
	if err != nil {
		return result, err
	}
	if grant.Authorization != b.Authorization || grant.Plan.Placement != b.Placement {
		return result, model.ErrConflict
	}
	if err = dispatch.CheckContinuationBinding(ctx, p.Scope, b, grant.Plan); err != nil {
		return result, err
	}
	if p.Operation == "inspect_bound" {
		if grant.Binding == nil || *grant.Binding != b {
			return result, model.ErrConflict
		}
		d, err := s.snapshot(ctx, p.RequestID)
		if err != nil {
			return result, err
		}
		if d.request.Answer == nil || d.source.ResolvedBy != humanActor || storage.DecisionFingerprint([]byte(d.source.Answer)) != grant.AnswerDigest {
			return result, model.ErrConflict
		}
		result.Decision = &executor.ResumeDecision{ID: p.RequestID, DecisionType: "answer", Question: d.request.Question, Answer: d.source.Answer}
		result.Binding = &b
		return result, nil
	}
	_, start, _, err := dispatch.PlanContinuation(ctx, p.Scope, grant.Plan.Source, b.Placement)
	if err != nil {
		return result, err
	}
	if start.AuthorizationDigest != grant.Authorization.PlanDigest {
		return result, model.ErrConflict
	}
	actor := host.RedispatchClaimant
	if b.Placement == "adhoc" {
		actor = dispatch.ContinuationActor(start, b.RunID)
	}
	err = s.Store.WithTx(ctx, func(tx storage.Store) error {
		if grant.Binding != nil {
			if *grant.Binding == b {
				return nil
			}
			return model.ErrConflict
		}
		task, err := tx.GetTask(ctx, grant.Plan.Source.TaskID)
		if err != nil {
			return err
		}
		if task.Status != model.TaskStatusInProgress || task.ClaimedBy != grant.Claim || task.LockedBy != "" || timefmt.Format(task.UpdatedAt) != grant.Stamp {
			return model.ErrConflict
		}
		if err = sqlite.BindContinuation(ctx, tx, p.RequestID, b); err != nil {
			return err
		}
		svc := s.Runs.Tasks.InTransaction(tx)
		patch := transitionLifecyclePatch(task.Status, task.Status, task.UpdatedAt, actor, nil)
		if _, err = svc.updateTaskLifecycle(ctx, task.ID, patch); err != nil {
			return err
		}
		return svc.taskAuditor().logWorkEvent(ctx, task.ID, actor, model.WorkLogEventClaim, "adopted answered run "+p.RequestID)
	})
	result.Binding = &b
	return result, err
}

// PoolContinuation derives both the marker and the decision from the held
// provider transaction, never from worker-supplied import parameters.
func PoolContinuation(ctx context.Context, tx storage.Store, run executor.RunBinding, task, root string) (*sqlite.Continuation, *executor.ParkedStart, *executor.ResumeDecision, error) {
	c, err := sqlite.ReadContinuation(ctx, tx, "", run.RunID)
	if errors.Is(err, model.ErrNotFound) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	if !c.Matches(run, task) {
		return nil, nil, nil, model.ErrConflict
	}
	b, err := tx.(storage.RunDecisionTx).RunBinding(ctx, c.RequestID)
	if err != nil {
		return nil, nil, nil, err
	}
	if b == nil || b.Receipt == nil || b.Receipt.Answer == nil || b.Fingerprint != c.Plan.Source.Fingerprint || b.RunID != run.PredecessorRunID {
		return nil, nil, nil, model.ErrConflict
	}
	r := b.Receipt
	var answer string
	for _, o := range r.Options {
		if o.Key == r.Answer.Option && o.Effect == "redirected" {
			answer = o.Label
		}
	}
	if r.Answer.Note != "" {
		answer += "\n" + r.Answer.Note
	}
	if storage.DecisionFingerprint([]byte(answer)) != c.AnswerDigest {
		return nil, nil, nil, model.ErrConflict
	}
	_, start, _, err := dispatch.PlanContinuation(ctx, root, c.Plan.Source, "pool")
	if err != nil {
		return nil, nil, nil, err
	}
	if start.AuthorizationDigest != c.Authorization.PlanDigest {
		return nil, nil, nil, model.ErrConflict
	}
	start.TargetRunID = run.RunID
	start.DecisionID = c.RequestID
	start.DecisionType = "answer"
	return c, &start, &executor.ResumeDecision{ID: c.RequestID, DecisionType: "answer", Question: r.Question, Answer: answer}, nil
}
