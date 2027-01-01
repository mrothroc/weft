package service

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// DecisionPublicationBackend is explicit inactive composition. No production
// router or capability advertisement constructs it before the ownership cutover.
type DecisionPublicationBackend struct {
	Store   *sqlite.DecisionContextStore
	Worker  *sqlite.SQLiteTaskLeaser
	Adhoc   *AdhocTaskCoordinator
	Tasks   func(storage.Store) *TaskService
	History storage.DecisionHistoryAuthorizer
}

var _ daemonproto.OutsideDecisionBackend = (*DecisionPublicationBackend)(nil)

// The general store deliberately omits transaction-only capabilities. Adapt
// once at the callback boundary; subsequent operations use the narrow contract.
type decisionPublicationTransaction interface {
	storage.Store
	storage.EscalationPauseStore
	storage.DecisionRepository
}

func publicationTransaction(tx storage.Store) (decisionPublicationTransaction, error) {
	scoped, ok := tx.(decisionPublicationTransaction)
	if !ok {
		return nil, daemonproto.Error(transport.ProtocolCodeInternal, "native publication transaction capabilities unavailable")
	}
	return scoped, nil
}

func (b *DecisionPublicationBackend) Contract(ctx context.Context, p daemonproto.OutsideDecisionContractParams) (daemonproto.OutsideDecisionContractResult, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return daemonproto.OutsideDecisionContractResult{}, err
	}
	if _, err = daemonproto.DecodeOutsideDecisionContractParams(raw); err != nil {
		return daemonproto.OutsideDecisionContractResult{}, err
	}
	life, err := b.Store.DispatchAcceptanceContract(ctx)
	if err != nil {
		return daemonproto.OutsideDecisionContractResult{}, err
	}
	return daemonproto.OutsideDecisionContractResult{Version: 1, ProviderNamespace: life.ProviderNamespace, Contract: daemonproto.OutsideDecisionContract, LifecycleContract: daemonproto.DispatchLifecycleContract, SettlementContract: daemonproto.DispatchSettlementContract, Coherence: daemonproto.OutsideDecisionCoherence, Reservation: daemonproto.OutsideDecisionReservation, Publication: daemonproto.OutsideDecisionPublication, OutcomeAuthorization: daemonproto.OutsideDecisionOutcomeAuthorization, Methods: daemonproto.OutsideDecisionMethods()}, nil
}
func (b *DecisionPublicationBackend) Context(ctx context.Context, p daemonproto.OutsideDecisionContextParams) (daemonproto.OutsideDecisionContextResult, error) {
	return b.Store.Context(ctx, p)
}
func (b *DecisionPublicationBackend) Inventory(ctx context.Context, p daemonproto.OutsideDecisionInventoryParams) (daemonproto.OutsideDecisionInventoryResult, error) {
	return b.Store.DecisionInventory(ctx, p)
}
func (b *DecisionPublicationBackend) SelectionAuthorize(ctx context.Context, p daemonproto.OutsideDecisionSelectionAuthorizeParams) (daemonproto.OutsideDecisionSelectionAuthorizeResult, error) {
	if b.Worker == nil {
		return daemonproto.OutsideDecisionSelectionAuthorizeResult{}, errors.New("worker selection authority unavailable")
	}
	return b.Worker.AuthorizeDecisionSelection(ctx, b.Store, p)
}
func (b *DecisionPublicationBackend) SelectionRead(ctx context.Context, p daemonproto.OutsideDecisionSelectionReadParams) (daemonproto.OutsideDecisionSelectionReadResult, error) {
	return b.Store.ReadDecisionSelection(ctx, p, b.History)
}
func (b *DecisionPublicationBackend) PublicationRead(ctx context.Context, p daemonproto.OutsideDecisionPublicationReadParams) (daemonproto.OutsideDecisionPublicationReadResult, error) {
	return b.Store.ReadDecisionPublication(ctx, p, b.History)
}
func (b *DecisionPublicationBackend) pause(ctx context.Context, tx storage.Store, event executor.EscalationEvent) error {
	scoped, err := publicationTransaction(tx)
	if err != nil {
		return err
	}

	if b.Tasks == nil {
		return errors.New("native task service unavailable")
	}
	svc := b.Tasks(tx).InTransaction(tx)
	svc.escalationPause = scoped
	task, err := tx.GetTask(ctx, event.TaskID)
	if err != nil {
		return err
	}
	actor := ""
	if binding, ok := executor.LeaseBindingFromContext(ctx); ok {
		actor = binding.ExecutionID
	}
	_, err = svc.PauseTask(ctx, event.TaskID, TaskPauseCommand{Reason: event.Reason, ExpectedUpdatedAt: &task.UpdatedAt, Force: true, ChangedBy: actor})
	return err
}
func (b *DecisionPublicationBackend) Publish(ctx context.Context, p daemonproto.OutsideDecisionPublishParams) (out daemonproto.OutsideDecisionPublishResult, err error) {
	// Keep the dispatch closed even if another authority kind is added to the
	// public protocol. Each supported kind requires exactly its own arm.
	switch p.Authority.Kind {
	case "worker":
		if p.Authority.Worker == nil || p.Authority.Adhoc != nil {
			return out, daemonproto.LifecycleInvalid("outside_decision_authority")
		}
	case "adhoc":
		if p.Authority.Adhoc == nil || p.Authority.Worker != nil {
			return out, daemonproto.LifecycleInvalid("outside_decision_authority")
		}
	default:
		return out, daemonproto.LifecycleInvalid("outside_decision_authority")
	}

	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeOutsideDecisionPublishParams(raw)
	if err != nil {
		return out, err
	}
	if b.Tasks == nil {
		return out, errors.New("native task service unavailable")
	}
	if p.Authority.Kind == "worker" {
		if b.Worker == nil {
			return out, errors.New("worker publication authority unavailable")
		}
		return b.Worker.PublishDecision(ctx, b.Store, p, b.pause)
	}
	if b.Adhoc == nil || b.Adhoc.Store != b.Store {
		return out, errors.New("signed publication owner unavailable")
	}
	effect := p.Authority.Adhoc.Effect
	result, err := b.Adhoc.applyWithStep(ctx, effect, func(ctx context.Context, tx storage.Store, pEffect daemonproto.AdhocEffectParams, cmd AdhocTaskCommand, _ *ClaimReceipt) (string, error) {
		phase, e := sqlite.RequireAdhocReferenceGuard(ctx, tx, pEffect)
		if e != nil {
			return "", e
		}
		if _, e = requireAdhocActiveTask(ctx, tx, pEffect, cmd, phase); e != nil {
			return "", e
		}

		r, e := sqlite.PublishSignedDecision(ctx, tx, p, b.Adhoc.now(), func(ctx context.Context, tx storage.Store, event executor.EscalationEvent) error {
			scoped, e := publicationTransaction(tx)
			if e != nil {
				return e
			}
			svc := b.Tasks(scoped).InTransaction(scoped)
			svc.escalationPause = scoped
			task, e := tx.GetTask(ctx, event.TaskID)
			if e != nil {
				return e
			}
			_, e = svc.PauseTask(ctx, event.TaskID, TaskPauseCommand{Reason: event.Reason, ExpectedUpdatedAt: &task.UpdatedAt, Force: true, ChangedBy: pEffect.Operation.ActorID})
			return e
		})
		if e != nil {
			return "", e
		}
		out = daemonproto.OutsideDecisionPublishResult{Version: 1, ProviderNamespace: r.ProviderNamespace, Receipt: r}
		return "closing", sqlite.SetAdhocReferenceGuardPhase(ctx, tx, pEffect, "closing")
	}, func(ctx context.Context, tx storage.Store, r daemonproto.AdhocEffectResult) error {
		if r.Receipt.Phase == "refused" {
			return errors.New(r.Receipt.Refusal)
		}
		scoped, e := publicationTransaction(tx)
		if e != nil {
			return e
		}
		receipt, e := scoped.ReadDecisionPublication(ctx, p.ExpectedProviderNamespace, p.OutcomeID)
		if e != nil {
			return e
		}
		source, e := daemonproto.OutsideDecisionAuthoritySource(p.Authority)
		if e != nil {
			return e
		}
		digest, e := daemonproto.OutsideDecisionSourceDigest(source)
		if e != nil {
			return e
		}
		if receipt.RequestDigest != p.RequestDigest || receipt.SelectedEventID != p.SelectedEventID || receipt.SourceBindingDigest != digest {
			return errors.New("publication replay conflict")
		}
		out = daemonproto.OutsideDecisionPublishResult{Version: 1, ProviderNamespace: receipt.ProviderNamespace, Receipt: receipt}
		return nil
	})
	if err == nil && result.Receipt.Phase == "refused" {
		err = errors.New(result.Receipt.Refusal)
	}
	if err != nil {
		return daemonproto.OutsideDecisionPublishResult{}, err
	}
	return out, nil
}
