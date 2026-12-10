package pluginserver

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func localAdhocAttachmentScope(ctx context.Context, store storage.Store, audience, root string) (daemonproto.AdhocAttachmentScope, error) {
	scope, err := readLocalAdhocAttachmentScope(ctx, store, audience, root)
	if errors.Is(err, context.DeadlineExceeded) {
		return scope, daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
	}
	return scope, err
}

// readLocalAdhocAttachmentScope shares provider-owned scope derivation between
// ordinary contracts and restricted inspection, which can surface the deadline.
func readLocalAdhocAttachmentScope(ctx context.Context, store storage.Store, audience, root string) (daemonproto.AdhocAttachmentScope, error) {
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return daemonproto.AdhocAttachmentScope{}, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	id, err := sqlite.AdhocStoreID(ctx, store)
	if err != nil {
		refusal := daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
		if errors.Is(err, context.DeadlineExceeded) {
			return daemonproto.AdhocAttachmentScope{}, errors.Join(refusal, context.DeadlineExceeded)
		}
		return daemonproto.AdhocAttachmentScope{}, refusal
	}
	return daemonproto.AdhocAttachmentScope{Audience: audience, ProviderNamespace: "local:" + id, StoreID: id, ProviderPartition: "local", SourceRoot: physical}, nil
}

// ServeAdhocIssuerInspection runs before the normal plugin initializer. No
// storage/tool/worker/meta component, migration, heartbeat or refresh is started.
func ServeAdhocIssuerInspection(ctx context.Context, root, dbPath, version string, input io.Reader, output io.Writer) error {
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	// Reject redirection while the supplied path is still available. The
	// read-only store opener checks the regular file and schema.
	storePath, err := filepath.EvalSymlinks(dbPath)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(physical, storePath)
	if err != nil || !filepath.IsLocal(relative) || storePath != dbPath {
		return errors.New("inspection store must be inside selected source")
	}
	var nonce [32]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	incarnation := base64.RawURLEncoding.EncodeToString(nonce[:])
	registry := NewRegistry()
	registerWorkspaceRecoveryInspection(registry, physical, storePath)
	registry.Register("daemon", daemonproto.MethodTaskAdhocContract, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		return inspectAdhocIssuerContract(ctx, raw, physical, storePath, incarnation)
	})
	return NewServer("weft-local", version, []string{"daemon"}, registry).Serve(ctx, input, output)
}

func inspectAdhocIssuerContract(ctx context.Context, raw json.RawMessage, physical, storePath, incarnation string) (_ json.RawMessage, err error) {
	if _, err = daemonproto.DecodeAdhocContractParams(raw); err != nil {
		return nil, err
	}
	store, err := sqlite.NewInspectionContext(ctx, storePath)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_provider_unavailable")
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	scope, err := readLocalAdhocAttachmentScope(ctx, store, "weft-local", physical)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, context.DeadlineExceeded
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(daemonproto.NewAdhocContractResult(scope, incarnation))
}
