package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	hd "wefthq.dev/weft/sdlc-contract/humandecision"
)

// An omitted timeout selects the default. Zero polls once. Explicit null
// would be ambiguous for both timeouts and the replay identity.
type decisionField[T int | string] struct {
	Value   T    `json:"-"`
	Present bool `json:"-"`
}

func (f *decisionField[T]) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		return fmt.Errorf("null decision parameter")
	}
	f.Present = true
	return json.Unmarshal(data, &f.Value)
}

func (f decisionField[T]) or(fallback T) T {
	if f.Present {
		return f.Value
	}
	return fallback
}

type decisionOptions []struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}

func (o *decisionOptions) UnmarshalJSON(raw []byte) error {
	type plain decisionOptions
	return jsonstrict.Decode(raw, (*plain)(o))
}

type decisionListParams struct {
	TaskID       decisionField[string] `json:"task_id"`
	ProjectID    *string               `json:"project_id"`
	AllProjects  bool                  `json:"all_projects"`
	DecisionType string                `json:"type"`
	Status       string                `json:"status"`
	Limit        int                   `json:"limit"`
	Offset       int                   `json:"offset"`
	Version      decisionField[int]    `json:"contract_version"`
	View         decisionField[string] `json:"view"`
	Subject      decisionField[string] `json:"subject_kind"`
	State        decisionField[string] `json:"state"`
	Summary      bool                  `json:"summary"`
}

func checkDecisionVersion(v decisionField[int]) error {
	if v.or(hd.Version) != hd.Version {
		return &ProtocolError{Code: "FAILED_PRECONDITION", Message: "unsupported human decision contract version"}
	}
	return nil
}

func (p *Plugin) listHumanDecisions(ctx context.Context, req decisionListParams) (HandlerResult, error) {
	if err := checkDecisionVersion(req.Version); err != nil {
		return HandlerResult{}, err
	}
	subject := req.Subject.Value
	if req.TaskID.Present {
		if req.TaskID.Value == "" || req.Subject.or("run") != "run" {
			return HandlerResult{}, invalidParams("task_id requires run")
		}
		subject = "run"
	}
	if req.Subject.Present && subject != "project" && subject != "run" || req.DecisionType != "" || req.Status != "" || req.State.or("pending") == "" {
		return HandlerResult{}, invalidParams("invalid decision request filters")
	}
	svc := p.humanDecisions()
	if subject != "project" {
		var cancel context.CancelFunc
		ctx, cancel = svc.Runs.Scope(ctx)
		defer cancel()
	}
	scope, err := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
	if err != nil {
		return HandlerResult{}, err
	}
	pg := parsePagination(req.Limit, req.Offset)
	state := req.State.or("pending")
	filter := storage.HumanDecisionFilter{Subject: subject, TaskID: req.TaskID.Value, ProjectIDs: resolvedProjects(scope), State: state, Limit: pg.Limit + 1, Offset: pg.Offset}
	if req.Summary {
		if state != "pending" || req.AllProjects || req.Offset != 0 || len(scope.ProjectIDs) == 0 {
			return HandlerResult{}, invalidParams("summary requires scoped pending requests without offset")
		}
		filter.Limit = pg.Limit
		return pendingDecisionSummary(ctx, svc, filter)
	}
	rows, err := svc.List(ctx, filter)
	if err != nil {
		return HandlerResult{}, err
	}
	return packListPage(p, rows, pg, func(items []model.HumanDecisionRequest, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
		return scopedReadResult(result(struct {
			Version int `json:"contract_version"`
			mcp.PaginatedResult[json.RawMessage]
		}{hd.Version, page}), scope, map[string]any{"state": state, "view": "requests", "subject_kind": subject, "task_id": req.TaskID.Value})
	})
}

func decisionResult(v any, err error) (HandlerResult, error) {
	var recovery *service.RecoveryRequired
	if errors.As(err, &recovery) {
		return HandlerResult{}, &ProtocolError{Code: "FAILED_PRECONDITION", Message: recovery.Error(), Details: map[string]any{"error_kind": "decision_recovery_required", "request_id": recovery.ID}}
	}
	var conflict *model.DecisionAnswerConflict
	switch {
	case errors.As(err, &conflict):
		return HandlerResult{}, &ProtocolError{Code: "CONFLICT", Message: conflict.Error(), Details: map[string]any{"error_kind": "decision_answer_conflict", "request_id": conflict.RequestID, "state": conflict.State}}
	case errors.Is(err, context.DeadlineExceeded):
		return HandlerResult{}, errors.Join(err, &ProtocolError{Code: "TIMEOUT", Message: err.Error()})
	case errors.Is(err, context.Canceled):
		return HandlerResult{}, errors.Join(err, &ProtocolError{Code: "CANCELLED", Message: err.Error()})
	case errors.Is(err, model.ErrServiceUnavailable):
		return HandlerResult{}, &ProtocolError{Code: "FAILED_PRECONDITION", Message: "human decision store unavailable"}
	case err != nil:
		return HandlerResult{}, err
	}
	return result(v), nil
}

func (p *Plugin) registerHumanDecisionHandlers() {
	type requestParams struct {
		ProjectID string                `json:"project_id"`
		Question  string                `json:"question"`
		Options   decisionOptions       `json:"options"`
		Subject   decisionField[string] `json:"subject_kind"`
		Version   decisionField[int]    `json:"contract_version"`
	}
	type answerParams struct {
		ID        string                `json:"request_id"`
		Option    string                `json:"option"`
		Note      decisionField[string] `json:"note"`
		DecidedBy string                `json:"decided_by"`
		Version   decisionField[int]    `json:"contract_version"`
	}
	type cancelParams struct {
		ID      string                `json:"request_id"`
		Note    decisionField[string] `json:"note"`
		Version decisionField[int]    `json:"contract_version"`
	}
	type awaitParams struct {
		ID      string             `json:"request_id"`
		Timeout decisionField[int] `json:"timeout_seconds"`
		Version decisionField[int] `json:"contract_version"`
	}
	registerHandler(p, "decisions", "request", "decision request", func(ctx context.Context, req requestParams) (HandlerResult, error) {
		if err := checkDecisionVersion(req.Version); err != nil {
			return HandlerResult{}, err
		}
		if req.Subject.or("project") != "project" {
			return HandlerResult{}, invalidParams("only project questions may be requested")
		}
		options := make([]model.HumanDecisionOption, len(req.Options))
		for n, opt := range req.Options {
			options[n] = model.HumanDecisionOption{Key: opt.Key, Label: opt.Label}
		}
		return decisionResult(p.humanDecisions().Request(ctx, req.ProjectID, req.Question, options))
	})
	registerHandler(p, "decisions", "answer", "decision request", func(ctx context.Context, req answerParams) (HandlerResult, error) {
		if err := checkDecisionVersion(req.Version); err != nil {
			return HandlerResult{}, err
		}
		return decisionResult(p.humanDecisions().AnswerHumanDecision(ctx, req.ID, req.Option, req.Note.Value, req.DecidedBy))
	})
	registerHandler(p, "decisions", "cancel", "decision request", func(ctx context.Context, req cancelParams) (HandlerResult, error) {
		if err := checkDecisionVersion(req.Version); err != nil {
			return HandlerResult{}, err
		}
		return decisionResult(p.humanDecisions().Cancel(ctx, req.ID, req.Note.Value))
	})
	registerHandler(p, "decisions", "await", "decision request", func(ctx context.Context, req awaitParams) (HandlerResult, error) {
		if err := checkDecisionVersion(req.Version); err != nil {
			return HandlerResult{}, err
		}
		return decisionResult(p.humanDecisions().Await(ctx, req.ID, req.Timeout.or(10)))
	})
}

// The inbox provider can supply its acquisition budget at this single seam.
var decisionInboxBudget = func(ctx context.Context) (context.Context, context.CancelFunc) { return ctx, func() {} }

func (p *Plugin) humanDecisions() service.HumanDecisions {
	return service.HumanDecisions{Store: p.store, Runs: service.RunOwner{
		Root: p.projectRootResolved, Native: p.nativeDecisions, Inbox: p.escStore, Pending: p.PendingEscalations, Tasks: p.services.entity.Tasks, Gate: decisionGate, Budget: decisionInboxBudget,
	}}
}
