package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
)

// WithNativeDecisionOwner is explicit inactive composition; ordinary factories
// leave these collaborators absent until the coordinated ownership cutover.
func WithNativeDecisionOwner(deps Deps, owner public.OutsideDecisionBackend, settlement func(context.Context) (public.DispatchSettlementBackend, error)) (Deps, error) {
	if owner == nil || settlement == nil {
		return deps, errors.New("complete native decision owner required")
	}
	deps.DecisionContext, deps.DecisionSettlement = owner, settlement
	return deps, nil
}

func ownerContextCall[P, R any](ctx context.Context, s *Service, method string, p P, call func(context.Context, P) (R, error)) (out R, err error) {
	if s.deps.ValidateBindings != nil {
		if err = s.deps.ValidateBindings(method); err != nil {
			return out, err
		}
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	request, err := public.DecodeOutsideDecisionRequest(method, raw)
	if err != nil {
		return out, err
	}
	out, err = call(ctx, p)
	if err != nil {
		return out, SafeLifecycleDiagnostic(err)
	}
	raw, err = json.Marshal(out)
	if err != nil {
		return out, err
	}
	_, err = public.DecodeOutsideDecisionResponse(request, raw)
	return out, err
}
func (s *Service) loadNativeDecisionContext(ctx context.Context, id string) (*DispatchTask, *escalation.Escalation, error) {
	b := s.deps.DecisionContext
	contract, err := ownerContextCall(ctx, s, public.MethodOutsideDecisionContract, public.OutsideDecisionContractParams{Version: 1}, b.Contract)
	if err != nil {
		return nil, nil, err
	}
	params := public.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: contract.ProviderNamespace, RepoRoot: s.deps.ProjectRoot, EntityRef: id}
	view, err := ownerContextCall(ctx, s, public.MethodOutsideDecisionContext, params, b.Context)
	if err != nil {
		return nil, nil, err
	}
	if !view.EntityFound || !view.RedispatchEligible || len(view.Decisions) != 1 {
		return nil, nil, fmt.Errorf("owner context refuses redispatch: %s", view.RefusalReason)
	}
	attributes := map[string]string{}
	for _, key := range []string{"title", "project_id", "release_id", "project_name", "process_name"} {
		raw, ok := view.Entity.Attributes[key]
		var value string
		if !ok || json.Unmarshal(raw, &value) != nil {
			return nil, nil, errors.New("owner context attributes unavailable")
		}
		attributes[key] = value
	}
	task := &DispatchTask{ID: id, Title: attributes["title"], Status: view.Entity.Status, ProjectID: attributes["project_id"], ReleaseID: attributes["release_id"]}
	d := view.Decisions[0]
	metadata := cloneOptions(d.Metadata)
	if metadata == nil {
		metadata = map[string]string{}
	}
	metadata[public.OutsideDecisionContextRevision] = view.ContextRevision
	metadata["_settlement_revision"], metadata["_settlement_namespace"] = d.Revision, view.ProviderNamespace
	metadata["_owner_process_name"] = attributes["process_name"]
	esc := &escalation.Escalation{ID: d.ID, TaskID: d.EntityRef, Question: d.Question, Options: d.Options, Metadata: metadata, CreatedAt: d.CreatedAt, ExecutorName: d.ExecutorName, ContextSummary: d.ContextSummary, WorktreePath: d.WorktreePath}
	return task, esc, nil
}
func (s *Service) decisionSettlementBackend(ctx context.Context) (public.DispatchSettlementBackend, error) {
	if s.deps.DecisionSettlement != nil {
		return s.deps.DecisionSettlement(ctx)
	}
	remote, ok := s.deps.EscalationProvider.(RemoteSettlementProvider)
	if !ok {
		return nil, errors.New("provider settlement backend unavailable")
	}
	return remote.Backend(ctx)
}
