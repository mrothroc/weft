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

type decisionOptions []model.HumanDecisionOption

func (o *decisionOptions) UnmarshalJSON(raw []byte) error {
	return jsonstrict.Decode(raw, (*[]model.HumanDecisionOption)(o))
}

type decisionListParams struct {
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
	if req.Subject.or("project") != "project" || req.DecisionType != "" || req.Status != "" || req.State.or("pending") == "" {
		return HandlerResult{}, invalidParams("invalid decision request filters")
	}
	scope, err := p.resolveReadScope(ctx, req.ProjectID, req.AllProjects)
	if err != nil {
		return HandlerResult{}, err
	}
	pg := parsePagination(req.Limit, req.Offset)
	state := req.State.or("pending")
	rows, err := (service.HumanDecisions{Store: p.store}).List(ctx, storage.HumanDecisionFilter{ProjectIDs: resolvedProjects(scope), State: state, Limit: pg.Limit + 1, Offset: pg.Offset})
	if err != nil {
		return HandlerResult{}, err
	}
	return packListPage(p, rows, pg, func(_ []model.HumanDecisionRequest, page mcp.PaginatedResult[json.RawMessage]) HandlerResult {
		return scopedReadResult(result(struct {
			Version int `json:"contract_version"`
			mcp.PaginatedResult[json.RawMessage]
		}{hd.Version, page}), scope, map[string]any{"state": state, "view": "requests", "subject_kind": req.Subject.or("project")})
	})
}

func decisionResult(v any, err error) (HandlerResult, error) {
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
	svc := service.HumanDecisions{Store: p.store}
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
		return decisionResult(svc.Request(ctx, req.ProjectID, req.Question, req.Options))
	})
	registerHandler(p, "decisions", "answer", "decision request", func(ctx context.Context, req answerParams) (HandlerResult, error) {
		if err := checkDecisionVersion(req.Version); err != nil {
			return HandlerResult{}, err
		}
		return decisionResult(svc.AnswerHumanDecision(ctx, req.ID, req.Option, req.Note.Value, req.DecidedBy))
	})
	registerHandler(p, "decisions", "cancel", "decision request", func(ctx context.Context, req cancelParams) (HandlerResult, error) {
		if err := checkDecisionVersion(req.Version); err != nil {
			return HandlerResult{}, err
		}
		return decisionResult(svc.Cancel(ctx, req.ID, req.Note.Value))
	})
	registerHandler(p, "decisions", "await", "decision request", func(ctx context.Context, req awaitParams) (HandlerResult, error) {
		if err := checkDecisionVersion(req.Version); err != nil {
			return HandlerResult{}, err
		}
		return decisionResult(svc.Await(ctx, req.ID, req.Timeout.or(10)))
	})
}
