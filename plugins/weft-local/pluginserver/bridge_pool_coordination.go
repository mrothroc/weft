package pluginserver

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"time"
	"wefthq.dev/weft/internal/daemon/escalation"

	coord "wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

type poolCoordinationTrust struct {
	scope       coord.PoolScope
	keyID       string
	key         ed25519.PublicKey
	now         func() time.Time
	afterWriter func(context.Context, coord.PoolOperationRef) error
}

func registerPoolCoordination(r *Registry, p *weftlocal.Plugin, trust *poolCoordinationTrust) []string {
	handler := func(method string) MethodHandler {
		return func(ctx context.Context, raw json.RawMessage) (response json.RawMessage, failure error) {
			refuse := func() error {
				return &transport.ProtocolError{Code: transport.ProtocolCodeConflict, Message: "pool coordination authority unavailable"}
			}
			if trust == nil {
				return nil, refuse()
			}
			var request coord.PoolContractRequest
			var command coord.PoolCommand
			var ref coord.PoolOperationRef
			var witness coord.PoolWitness
			switch method {
			case coord.MethodPoolTaskContract:
				var err error
				request, err = coord.DecodeContractRequest(raw)
				if err != nil {
					return nil, err
				}
				if request.ProjectRoot != trust.scope.ProjectRoot {
					return nil, refuse()
				}
			case coord.MethodPoolTaskApply:
				apply, err := coord.DecodeApply(raw)
				if err != nil {
					return nil, err
				}
				command, ref, witness = apply.Command, apply.Command.Ref, apply.Witness
			default:
				lookup, err := coord.DecodeLookup(raw)
				if err != nil {
					return nil, err
				}
				ref, witness = lookup.Ref, lookup.Witness
			}
			if method != coord.MethodPoolTaskContract {
				if err := coord.Verify(trust.key, trust.keyID, method, trust.scope, ref, witness); err != nil {
					return nil, err
				}
			}
			if p.DaemonCapabilities().ProjectRoot() != trust.scope.ProjectRoot {
				return nil, refuse()
			}
			if ref.Kind == coord.KindEscalate && (method == coord.MethodPoolTaskApply || method == coord.MethodPoolTaskInspect) {
				var cancel context.CancelFunc
				ctx, cancel = escalation.WithInboxBudget(ctx)
				defer cancel()
				defer func() {
					if busy := weftlocal.InboxBusyProtocol(failure); busy != nil {
						failure = busy
					}
				}()
			}
			store := p.Store()
			identity, err := localAdhocAttachmentScope(ctx, store, trust.scope.Provider, trust.scope.ProjectRoot)
			if err != nil {
				return nil, err
			}
			namespace, err := sqlite.PoolProviderNamespace(ctx, store)
			if err != nil {
				return nil, err
			}
			if identity.StoreID != trust.scope.StoreID || namespace != trust.scope.ProviderNamespace {
				return nil, refuse()
			}
			pause, ok := store.(storage.EscalationPauseStore)
			if !ok {
				return nil, lifecycleBridgeUnavailable()
			}
			c := service.PoolCoordination{Store: store, Tasks: newRootTaskService(store, identity.SourceRoot, service.WithEscalationPauseStore(pause)),
				Now: trust.now, AfterWriter: trust.afterWriter}
			var result any
			switch method {
			case coord.MethodPoolTaskContract:
				result, err = c.Contract(ctx, request, trust.scope)
			case coord.MethodPoolTaskApply:
				result, err = c.Apply(ctx, command, witness.AdmitUntil)
			case coord.MethodPoolTaskInspect:
				result, err = c.Inspect(ctx, ref)
			case coord.MethodPoolTaskCancel:
				result, err = c.Cancel(ctx, ref)
			}
			if err != nil {
				return nil, err
			}
			if receipt, ok := result.(coord.PoolReceipt); ok && receipt.Result != nil &&
				receipt.Result.Terminal != nil && receipt.Result.Terminal.PauseID != "" {
				outbox, ok := store.(storage.EscalationOutboxStore)
				if !ok {
					return nil, lifecycleBridgeUnavailable()
				}
				if err := deliverPendingSchedulerEscalation(ctx, outbox, receipt.Result.Terminal.PauseID); err != nil {
					return nil, err
				}
			}
			return json.Marshal(result)
		}
	}
	return registerDaemonMethods(r, []daemonMethod{
		{coord.MethodPoolTaskContract, handler(coord.MethodPoolTaskContract)},
		{coord.MethodPoolTaskApply, handler(coord.MethodPoolTaskApply)},
		{coord.MethodPoolTaskInspect, handler(coord.MethodPoolTaskInspect)},
		{coord.MethodPoolTaskCancel, handler(coord.MethodPoolTaskCancel)},
	})
}
