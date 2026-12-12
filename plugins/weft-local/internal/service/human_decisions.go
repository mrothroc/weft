package service

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	hd "wefthq.dev/weft/sdlc-contract/humandecision"
)

// HumanDecisions uses the local stdio principal. Attribution is never
// supplied by the tool caller.
type HumanDecisions struct {
	Store storage.TxStore
	Runs  RunOwner
}

const humanActor = "operator"

func decisionPort(tx storage.Store) (storage.HumanDecisionTx, error) {
	port, ok := tx.(storage.HumanDecisionTx)
	if !ok {
		return nil, model.ErrServiceUnavailable
	}
	return port, nil
}

func (s HumanDecisions) Request(ctx context.Context, project, question string, options []model.HumanDecisionOption) (*model.HumanDecisionRequest, error) {
	if paramcontract.IsBlank(question) || len(options) == 0 {
		return nil, fmt.Errorf("question and choices required: %w", model.ErrInvalid)
	}
	seen := make(map[string]bool, len(options))
	for _, opt := range options {
		if !hd.ValidateOptionKey(opt.Key) || seen[opt.Key] || paramcontract.IsBlank(opt.Label) {
			return nil, fmt.Errorf("invalid or duplicate option: %w", model.ErrInvalid)
		}
		seen[opt.Key] = true
	}
	id, err := model.GenerateID()
	if err != nil {
		return nil, err
	}
	now := timefmt.Format(time.Now())
	r := &model.HumanDecisionRequest{
		Version: hd.Version, ID: "p." + id, ProjectID: project, SubjectKind: "project",
		Question: question, Options: slices.Clone(options), RequestedBy: humanActor,
		CreatedAt: now, UpdatedAt: now, State: "pending", Revision: 1,
	}
	err = s.Store.WithTx(ctx, func(tx storage.Store) error {
		if _, err := tx.GetProject(ctx, project); err != nil {
			return err
		}
		port, err := decisionPort(tx)
		if err != nil {
			return err
		}
		return port.CreateHumanDecision(ctx, r)
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

func (s HumanDecisions) List(ctx context.Context, f storage.HumanDecisionFilter) (rows []model.HumanDecisionRequest, err error) {
	switch f.State {
	case "":
		f.State = "pending"
	case "pending", "answered", "cancelled", "all":
	default:
		return nil, model.ErrInvalid
	}
	if f.Subject != "project" && s.Runs.Inbox != nil {
		return s.listRuns(ctx, f)
	}
	if f.Subject == "run" {
		return nil, nil
	}
	err = storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
		if storeinit.IsEmptyReadStore(tx) {
			return nil
		}
		port, e := decisionPort(tx)
		if e != nil {
			return e
		}
		rows, e = port.ListHumanDecisions(ctx, f)
		return e
	})
	return
}

func (s HumanDecisions) read(ctx context.Context, id string) (r *model.HumanDecisionRequest, err error) {
	if strings.HasPrefix(id, "r.") {
		d, err := s.snapshot(ctx, id)
		if err != nil {
			return nil, err
		}
		if d.request.RecoveryRequired {
			return nil, &RecoveryRequired{id, model.ErrConflict}
		}
		return &d.request, nil
	}
	err = storage.ReadTx(ctx, s.Store, func(tx storage.Store) error {
		if storeinit.IsEmptyReadStore(tx) {
			return model.ErrNotFound
		}
		port, e := decisionPort(tx)
		if e != nil {
			return e
		}
		r, e = port.GetHumanDecision(ctx, id)
		return e
	})
	return
}

type DecisionWait struct {
	Version  int                         `json:"contract_version"`
	Request  *model.HumanDecisionRequest `json:"request"`
	TimedOut bool                        `json:"timed_out"`
}

// Await takes a fresh snapshot at every tick, including at expiry. The
// timer runs outside the store, so a writer can always settle the request.
func (s HumanDecisions) Await(ctx context.Context, id string, seconds int) (DecisionWait, error) {
	if seconds < 0 || seconds > 20 {
		return DecisionWait{}, model.ErrInvalid
	}
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		if err := ctx.Err(); err != nil {
			return DecisionWait{}, err
		}
		r, err := s.read(ctx, id)
		if err != nil {
			return DecisionWait{}, err
		}
		remaining := time.Until(deadline)
		if r.State != "pending" || remaining <= 0 {
			return DecisionWait{Version: hd.Version, Request: r, TimedOut: r.State == "pending"}, nil
		}
		timer := time.NewTimer(min(remaining, 100*time.Millisecond))
		select {
		case <-ctx.Done():
			timer.Stop()
			return DecisionWait{}, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s HumanDecisions) AnswerHumanDecision(ctx context.Context, id, option, note, role string) (*model.HumanDecisionRequest, error) {
	if role != model.DecidedByHuman {
		return nil, fmt.Errorf("only human decisions are supported: %w", model.ErrInvalid)
	}
	a := model.DecisionAnswerReceipt{RequestID: id, Option: option, Note: note, DecidedBy: role, Actor: humanActor, Effect: "recorded"}
	if strings.HasPrefix(id, "r.") {
		out, err := s.answerRun(ctx, "", a)
		return out.Request, err
	}
	return s.settle(ctx, id, &a, note)
}

func (s HumanDecisions) Cancel(ctx context.Context, id, note string) (*model.HumanDecisionRequest, error) {
	if strings.HasPrefix(id, "r.") {
		if _, err := s.snapshot(ctx, id); err != nil {
			return nil, err
		}
		return nil, model.ErrServiceUnavailable
	}
	return s.settle(ctx, id, nil, note)
}

// The writer is reserved before the lookup. A replay reads the exact
// persisted receipt without creating a second decision or timestamp.
func (s HumanDecisions) settle(ctx context.Context, id string, a *model.DecisionAnswerReceipt, note string) (*model.HumanDecisionRequest, error) {
	var r *model.HumanDecisionRequest
	err := s.Store.WithTx(ctx, func(tx storage.Store) error {
		port, err := decisionPort(tx)
		if err != nil {
			return err
		}
		r, err = port.GetHumanDecision(ctx, id)
		if err != nil {
			return err
		}
		if r.State != "pending" {
			if a != nil && r.Answer != nil && a.Option == r.Answer.Option && a.Note == r.Answer.Note &&
				a.DecidedBy == r.Answer.DecidedBy && a.Actor == r.Answer.Actor {
				return nil
			}
			if a == nil && r.Cancellation != nil && r.Cancellation.Note == note && r.Cancellation.Actor == humanActor {
				return nil
			}
			return &model.DecisionAnswerConflict{RequestID: id, State: r.State}
		}
		r.UpdatedAt = max(r.CreatedAt, timefmt.Format(time.Now()))
		if a == nil {
			r.State = "cancelled"
			r.Cancellation = &model.DecisionCancellation{Actor: humanActor, Note: note, CancelledAt: r.UpdatedAt}
		} else {
			a.DecidedAt = r.UpdatedAt
			if err := recordHumanAnswer(ctx, tx, r, a); err != nil {
				return err
			}
			r.State = "answered"
			r.Answer = a
		}
		return port.SettleHumanDecision(ctx, r)
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}

func recordHumanAnswer(ctx context.Context, tx storage.Store, r *model.HumanDecisionRequest, a *model.DecisionAnswerReceipt) error {
	var label string
	var alternatives []string
	for _, opt := range r.Options {
		if opt.Key == a.Option {
			label = opt.Label
		} else {
			alternatives = append(alternatives, opt.Key+" — "+opt.Label)
		}
	}
	if label == "" {
		return fmt.Errorf("unknown option key: %w", model.ErrInvalid)
	}
	rationale := a.Note
	if paramcontract.IsBlank(rationale) {
		rationale = label
	}
	d, err := NewKnowledgeService(tx).Decide(ctx, model.CreateDecision{
		ProjectID: r.ProjectID, DecisionType: model.DecisionTypeProcess, Status: model.DecisionStatusApproved, DecidedBy: a.DecidedBy,
		Title:       fmt.Sprintf("[%s] %s — %s", r.ID, a.Option, label),
		Description: fmt.Sprintf("%s\n%s at %s", r.Question, a.Actor, a.DecidedAt), Rationale: rationale, Alternatives: alternatives,
	})
	if err != nil {
		return err
	}
	a.KnowledgeDecisionID = d.ID
	return nil
}
