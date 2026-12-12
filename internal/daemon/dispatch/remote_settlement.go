package dispatch

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/dispatcherrors"
	"wefthq.dev/weft/internal/daemon/escalation"
)

type RemoteEscalationContext struct {
	Escalation          *escalation.Escalation
	Revision, Namespace string
}

// RemoteSettlementProvider is composed only for a nonlocal pinned owner. Local
// AtomicResolver wrappers must not implement it merely to probe a fallback.
type RemoteSettlementProvider interface {
	Backend(context.Context) (daemonproto.DispatchSettlementBackend, error)
	PendingForTask(context.Context, string) ([]RemoteEscalationContext, error)
}

func (s *Service) pendingForRedispatch(ctx context.Context, task string) ([]*escalation.Escalation, error) {
	remote, ok := s.deps.EscalationProvider.(RemoteSettlementProvider)
	if !ok {
		if local, ok := s.deps.EscalationProvider.(interface {
			PendingLocalEscalations(context.Context, string) ([]*escalation.Escalation, error)
		}); ok {
			return local.PendingLocalEscalations(ctx, task)
		}
		return s.deps.EscalationProvider.ListPendingEscalations(ctx)
	}
	rows, err := remote.PendingForTask(ctx, task)
	if err != nil {
		return nil, err
	}
	out := make([]*escalation.Escalation, 0, len(rows))
	for _, row := range rows {
		if row.Escalation == nil || row.Escalation.TaskID != task || !daemonproto.ValidLifecycleID(row.Revision) || !daemonproto.ValidLifecycleID(row.Namespace) {
			return nil, dispatcherrors.ErrAtomicResolutionUnavailable
		}
		copy := *row.Escalation
		copy.Metadata = cloneOptions(copy.Metadata)
		if copy.Metadata == nil {
			copy.Metadata = map[string]string{}
		}
		copy.Metadata["_settlement_revision"] = row.Revision
		copy.Metadata["_settlement_namespace"] = row.Namespace
		out = append(out, &copy)
	}
	return out, nil
}

func (s *Service) journalProviderResolution(ctx context.Context, r admissionstore.Record, state admissionstore.Submission) (err error) {
	var frozen redispatchAdmissionSnapshot
	if err := json.Unmarshal(r.FrozenRequest, &frozen); err != nil {
		return atomicSettlementError(err)
	}
	if r.Kind != "redispatch" || frozen.Esc == nil || frozen.Esc.TaskID != frozen.Request.TaskID || state.Provider == nil || state.Provider.Settlement == nil {
		return atomicSettlementError(admissionstore.ErrConflict)
	}
	answer, actor := fmt.Sprintf("redispatched with model %s", frozen.Outcome.Model), "daemon:redispatch"
	ack, err := s.journal().ProviderResolutionAcknowledged(ctx, r, answer, actor)
	if err != nil {
		return atomicSettlementError(err)
	}
	if ack {
		return nil
	}
	b, err := s.decisionSettlementBackend(ctx)
	if err != nil {
		return atomicSettlementError(err)
	}
	if b == nil {
		return atomicSettlementError(dispatcherrors.ErrAtomicResolutionUnavailable)
	}
	b = NewBoundSettlementBackend(b, s.deps.ValidateBindings)
	contract, err := b.Contract(ctx)
	if err != nil {
		return atomicSettlementError(err)
	}
	if contract.ProviderNamespace != state.Provider.Namespace {
		return atomicSettlementError(dispatcherrors.ErrNamespace)
	}
	q := s.deps.Enqueuer
	if frozen.Outcome.Queue == "local" {
		q = s.deps.LocalEnqueuer
	}
	_, epoch, state, err := s.openProviderEpoch(ctx, r, q, state)
	if err != nil {
		return atomicSettlementError(err)
	}
	read := func() error {
		snapshot, e := b.Read(ctx, epoch)
		if e != nil {
			return SafeLifecycleDiagnostic(e)
		}
		raw, e := json.Marshal(snapshot)
		if e != nil {
			return e
		}
		if e = s.checkAdmissionBinding(); e != nil {
			return e
		}
		state, e = s.journal().SettleSettlementSnapshot(ctx, r, epoch, raw)
		return e
	}
	if err = read(); err != nil {
		return err
	}
	if state.Effects["resolve"].State == "ack" {
		return nil
	}
	a := state.Provider.AcceptedReceipt
	if a == nil {
		return atomicSettlementError(admissionstore.ErrConflict)
	}
	command := daemonproto.DispatchSettlementCommand{Kind: "resolve", EscalationRevision: state.Provider.Settlement.Revision, Answer: answer, Actor: actor, AcceptanceEffectID: a.EffectID, AcceptanceCommandDigest: a.CommandDigest}
	params, err := s.journal().GrantProviderResolution(ctx, r, epoch, command)
	if err != nil {
		return atomicSettlementError(err)
	}
	if _, err = b.Apply(ctx, params); err != nil {
		return SafeLifecycleDiagnostic(err)
	}
	return read()
}
