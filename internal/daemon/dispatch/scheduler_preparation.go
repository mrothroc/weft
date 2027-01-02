package dispatch

import (
	"context"
	"encoding/json"
	"wefthq.dev/weft/core/jsonstrict"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/queuecontract"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

type schedulerSelectionKey struct{}
type schedulerWorkInputKey struct{}

// schedulerHydrationContext preserves the captured public work record through
// shared preparation. It carries input only, never additional lease authority.
func schedulerHydrationContext(ctx context.Context, taskID string) map[string]any {
	input := map[string]any{"task_id": taskID}
	if item, ok := ctx.Value(schedulerWorkInputKey{}).(daemonproto.WorkItem); ok {
		input = queuecontract.BuildHydrationContext(hostproto.WorkItemFromWire(item))
		input["task_id"] = taskID
	}
	return input
}

func schedulerSelection(ctx context.Context) (daemonproto.SchedulerDispatchSelection, bool) {
	p, ok := ctx.Value(schedulerSelectionKey{}).(daemonproto.SchedulerDispatchSelection)
	return p, ok
}

// SchedulerSelectionFromContext returns the validated selection carried through
// shared dispatch preparation. Protocol read adapters forward its identity only.
func SchedulerSelectionFromContext(ctx context.Context) *daemonproto.SchedulerDispatchSelection {
	selection, ok := schedulerSelection(ctx)
	if !ok {
		return nil
	}
	return &selection
}

// PrepareSchedulerDispatch enters the one pool preparation/publication use case.
// Reservation quota is already durable before the producer sends Lease.
func (s *Service) PrepareSchedulerDispatch(ctx context.Context, input EnqueueInput, lease daemonproto.SchedulerLeaseResult, cfg ConfigSnapshot) (*PreparedEnqueue, error) {
	raw, err := json.Marshal(lease)
	if err != nil {
		return nil, err
	}
	lease, err = daemonproto.DecodeSchedulerLeaseResult(raw)
	if err != nil {
		return nil, err
	}
	if lease.State != "granted" || lease.GrantState != "ready" || lease.RepoRoot != s.deps.ProjectRoot || (input.TaskID != "" && input.TaskID != lease.Grant.Item.Key) || input.AdmissionKey != "" && input.AdmissionKey != lease.AdmissionKey || input.SchedulerOrigin != nil || input.Prompt != "" || input.TargetRoot != "" && input.TargetRoot != lease.RepoRoot {
		return nil, daemonproto.LifecycleInvalid("scheduler_selection")
	}
	origin := daemonproto.SchedulerDispatchOrigin{ProviderNamespace: lease.ProviderNamespace, RepoRoot: lease.RepoRoot, WorkKey: lease.Grant.Item.Key, OccurrenceID: lease.OccurrenceID, AdmissionKey: lease.AdmissionKey}
	input.SchedulerOrigin = &origin
	input.AdmissionKey = lease.AdmissionKey
	input.TaskID = lease.Grant.Item.Key
	_, queue, err := s.selectTaskEnqueuer(input.Target)
	if err != nil {
		return nil, err
	}
	identity, err := s.admissionIdentity("scheduler", queue, input.AdmissionKey, input, cfg)
	if err != nil {
		return nil, err
	}
	slot, err := s.journal().ReadSchedulerCapacity(ctx, lease.ReservationID)
	if err != nil {
		return nil, err
	}
	if slot.RetiredAt != nil {
		return nil, admissionstore.ErrSchedulerCapacityRetired
	}
	if _, err = s.journal().AttachSchedulerOccurrence(ctx, slot, identity.Scope, lease); err != nil {
		return nil, err
	}
	selection := daemonproto.SchedulerDispatchSelection{Origin: origin, Source: lease.Grant.Acquisition}
	ctx = context.WithValue(ctx, schedulerWorkInputKey{}, lease.Grant.Item)
	return s.PrepareEnqueue(context.WithValue(ctx, schedulerSelectionKey{}, selection), input, cfg)
}

func (s *Service) prepareSchedulerReplacement(ctx context.Context, r admissionstore.Record, input EnqueueInput, cfg ConfigSnapshot, q TaskEnqueuer) (*PreparedEnqueue, error) {
	var frozen enqueueAdmissionSnapshot
	if err := json.Unmarshal(r.FrozenRequest, &frozen); err != nil {
		return nil, err
	}
	selection, ok := schedulerSelection(ctx)
	if !ok || frozen.SchedulerOrigin == nil || *frozen.SchedulerOrigin != selection.Origin {
		return nil, admissionstore.ErrConflict
	}
	if frozen.Request.Workflow == nil {
		return nil, &WorkflowRequiredError{}
	}
	// The selected R2 is new quota, not permission to reuse the retired R1 run.
	// Reuse the frozen workflow/spec/config, replacing only session ownership.
	identity, err := s.admissionIdentity("scheduler", frozen.Outcome.Queue, r.Key, input, cfg)
	if err != nil {
		return nil, err
	}
	if identity.Digest != r.Digest {
		return nil, admissionstore.ErrConflict
	}
	spec, err := LocalQueueSpecFromRequest(frozen.Request)
	if err != nil {
		return nil, err
	}
	if err := s.checkGateAudit(spec.Workflow, "pool", spec.RequiredEngine, spec.Contract, nil); err != nil {
		return nil, err
	}
	original, err := s.journal().SchedulerPreparation(ctx, r)
	if err != nil {
		return nil, err
	}
	return withPoolPreparation(s, ctx, identity, q, WorkSessionBegin{TaskID: input.TaskID, RepoRoot: frozen.RoutingRoot, AgentID: WorkSessionAgentEnqueue, ReleaseID: original.Begin.ReleaseID, Metadata: cloneOptions(original.Begin.Metadata)}, func(session, id string) (*PreparedEnqueue, error) {
		request := frozen.Request
		spec, err := schedulerReplacementSession(request.TaskSpec, session)
		if err != nil {
			return nil, err
		}
		request.TaskSpec = spec
		outcome := frozen.Outcome
		outcome.SessionID = session
		ownership := &sessionOwnership{held: true}
		p := &PreparedEnqueue{preparationID: id, storedTask: true, service: s, ownership: ownership, enqueuer: q, request: request, outcome: outcome, routingRoot: frozen.RoutingRoot, model: frozen.Model, replacingRun: r.Run.RunID}
		if err = s.resolveEnqueue(ctx, identity, p); err != nil {
			return nil, err
		}
		return p, nil
	})
}

func schedulerReplacementSession(spec json.RawMessage, session string) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := jsonstrict.Decode(spec, &object, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, admissionstore.ErrConflict
	}
	contextObject := map[string]json.RawMessage{}
	if value := object["context"]; len(value) > 0 {
		if err := json.Unmarshal(value, &contextObject); err != nil {
			return nil, err
		}
	}
	if contextObject == nil {
		contextObject = map[string]json.RawMessage{}
	}
	extra := map[string]json.RawMessage{}
	if value := contextObject["extra"]; len(value) > 0 {
		if err := json.Unmarshal(value, &extra); err != nil {
			return nil, err
		}
	}
	if extra == nil {
		extra = map[string]json.RawMessage{}
	}
	value, err := json.Marshal(session)
	if err != nil {
		return nil, err
	}
	extra[WorkSessionExtraKey] = value
	contextObject["extra"], err = json.Marshal(extra)
	if err != nil {
		return nil, err
	}
	object["context"], err = json.Marshal(contextObject)
	if err != nil {
		return nil, err
	}
	return json.Marshal(object)
}
