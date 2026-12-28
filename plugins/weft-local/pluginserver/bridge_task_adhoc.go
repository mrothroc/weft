package pluginserver

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// Launch trust is captured before spawn; issuer keys arrive only through a
// signed attachment on this same provider session. No host storage is opened.
func RegisterTaskAdhocHandlers(r *Registry, p *weftlocal.Plugin) []string {
	launch, err := daemonproto.DecodeAdhocLaunchBootstrap(json.RawMessage(os.Getenv(daemonproto.AdhocReferenceBootstrapEnv)))
	return registerTaskAdhocLaunchHandlers(r, p, launch, err)
}
func registerTaskAdhocLaunchHandlers(r *Registry, p *weftlocal.Plugin, launch daemonproto.AdhocLaunchBootstrap, launchErr error) []string {
	var mu sync.Mutex
	var state *daemonproto.AdhocIssuerAttachments
	var incarnation string
	audience := launch.Audience
	if audience == "" {
		audience = "weft-local"
	}
	root := p.DaemonCapabilities().ProjectRoot()
	coordinator := func(ctx context.Context) (*service.AdhocTaskCoordinator, error) {
		attachment, err := localAdhocAttachmentScope(ctx, p.Store(), audience, root)
		if err != nil {
			return nil, err
		}
		physical, id := attachment.SourceRoot, attachment.StoreID
		mu.Lock()
		if state == nil {
			var nonce [32]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				mu.Unlock()
				return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
			}
			incarnation = base64.RawURLEncoding.EncodeToString(nonce[:])
			state = daemonproto.NewAdhocIssuerAttachments(launch, incarnation, attachment)
		}
		attached := state.Bootstrap()
		mu.Unlock()
		return &service.AdhocTaskCoordinator{Attachment: attachment, Bootstrap: attached, RangeStart: taskRangeStart(root), Store: p.Store(), Root: physical, StoreID: id, TaskService: func(tx storage.Store) *service.TaskService {
			if p.ClaimAuthorshipEnforced() {
				return newArtifactTaskService(tx, physical, service.WithClaimAuthorshipEnforcement())
			}
			return newArtifactTaskService(tx, physical)
		}}, nil
	}
	contract := func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if _, err := daemonproto.DecodeAdhocContractParams(raw); err != nil {
			return nil, daemonproto.RedactAdhocProviderError(err)
		}
		c, err := coordinator(ctx)
		if err != nil {
			return nil, daemonproto.RedactAdhocProviderError(err)
		}
		return hostproto.MarshalResult(daemonproto.NewAdhocContractResult(c.Attachment, incarnation), "task ad hoc contract")
	}
	scope := func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		request, err := daemonproto.DecodeAdhocScopeParams(raw)
		if err != nil {
			return nil, daemonproto.RedactAdhocProviderError(err)
		}
		c, err := coordinator(ctx)
		if err != nil {
			return nil, daemonproto.RedactAdhocProviderError(err)
		}
		if len(c.Bootstrap.Keys) == 0 {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
		}
		if request.ExpectedScope != c.Attachment {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
		var value daemonproto.AdhocEffectScope
		err = storage.ReadTx(ctx, c.Store, func(tx storage.Store) error {
			var e error
			value, e = sqlite.AdhocTaskScope(ctx, tx, c.Attachment, request.TaskRef)
			return e
		})
		if err != nil {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_stale")
		}
		return hostproto.MarshalResult(daemonproto.AdhocScopeResult{Version: 2, AdhocEffectScope: value}, "task ad hoc scope")
	}
	handler := func(method string) MethodHandler {
		return func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			request, err := daemonproto.DecodeAdhocEffectRequest(method, raw)
			if err != nil {
				return nil, daemonproto.RedactAdhocProviderError(err)
			}
			c, err := coordinator(ctx)
			if err != nil {
				return nil, daemonproto.RedactAdhocProviderError(err)
			}
			if len(c.Bootstrap.Keys) == 0 {
				return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
			}
			var result daemonproto.AdhocEffectResult
			if method == daemonproto.MethodTaskAdhocInspect {
				result, err = c.Inspect(ctx, request)
			} else {
				result, err = c.Apply(ctx, request)
			}
			if err != nil {
				return nil, daemonproto.RedactAdhocProviderError(err)
			}
			return hostproto.MarshalResult(result, "task ad hoc receipt")
		}
	}
	cancel := func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		request, err := daemonproto.DecodeAdhocCancelParams(raw)
		if err != nil {
			return nil, daemonproto.RedactAdhocProviderError(err)
		}
		c, err := coordinator(ctx)
		if err != nil {
			return nil, daemonproto.RedactAdhocProviderError(err)
		}
		if len(c.Bootstrap.Keys) == 0 {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
		}
		result, err := c.Cancel(ctx, request)
		if err != nil {
			return nil, daemonproto.RedactAdhocProviderError(err)
		}
		return hostproto.MarshalResult(result, "task ad hoc cancellation")
	}
	attach := func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if launchErr != nil {
			return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
		}
		request, err := daemonproto.DecodeAdhocIssuerAttachment(raw)
		if err != nil {
			return nil, err
		}
		if _, err = coordinator(ctx); err != nil {
			return nil, daemonproto.RedactAdhocProviderError(err)
		}
		mu.Lock()
		current := state
		mu.Unlock()
		result, err := current.Attach(request)
		if err != nil {
			return nil, err
		}
		return hostproto.MarshalResult(result, "task ad hoc issuer attachment")
	}
	return registerDaemonMethods(r, []daemonMethod{
		{daemonproto.MethodTaskAdhocAttach, attach},
		{daemonproto.MethodTaskAdhocContract, contract},
		{daemonproto.MethodTaskAdhocScope, scope},
		{daemonproto.MethodTaskAdhocCancel, cancel},
		{daemonproto.MethodTaskAdhocFixPosition, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			q, err := daemonproto.DecodeFixQuery(raw)
			if err != nil {
				return nil, err
			}
			c, err := coordinator(ctx)
			if err != nil {
				return nil, daemonproto.RedactAdhocProviderError(err)
			}
			var pos daemonproto.FixPosition
			err = storage.ReadTx(ctx, c.Store, func(tx storage.Store) error {
				var e error
				pos, e = c.FixPosition(ctx, tx, q)
				return e
			})
			if errors.Is(err, model.ErrConflict) {
				return nil, daemonproto.ErrorWithKind("CONFLICT", "task or workflow no longer eligible", "fix_position_changed")
			}
			if errors.Is(err, model.ErrNotFound) {
				return nil, daemonproto.ErrorWithKind("CONFLICT", "no matching completed result", "fix_base_not_task_result")
			}
			if err != nil {
				return nil, daemonproto.RedactAdhocProviderError(err)
			}
			return hostproto.MarshalResult(pos, "fix position")
		}},
		{daemonproto.MethodTaskRangePosition, taskRangePositionHandler(p, root)},
		{daemonproto.MethodArtifactHookContract, artifactHookContract},
		{daemonproto.MethodTaskAdhocReserve, handler(daemonproto.MethodTaskAdhocReserve)},
		{daemonproto.MethodTaskAdhocApply, handler(daemonproto.MethodTaskAdhocApply)},
		{daemonproto.MethodTaskAdhocInspect, handler(daemonproto.MethodTaskAdhocInspect)},
		{daemonproto.MethodTaskAdhocRelease, handler(daemonproto.MethodTaskAdhocRelease)},
	})
}
