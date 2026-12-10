package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"sync"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// InactiveM0Selection explicitly selects an existing, inactive provider and its
// operator intent. Ordinary plugin startup never constructs this composition.
type InactiveM0Selection struct {
	DBPath, ProjectRoot, Namespace string
	Plan                           public.MaintenancePayload
}

type inactiveM0Backend struct {
	mu       sync.Mutex
	selected InactiveM0Selection
	owner    *sqlite.M0ProviderOwner
	closed   bool
}

// RegisterInactiveM0Handlers composes only the existing administrative methods.
// Construction is nonopening; the caller owns cleanup and server lifetime.
func RegisterInactiveM0Handlers(registry *Registry, selected InactiveM0Selection) (close func() error, err error) {
	if registry == nil {
		return nil, errors.New("inactive maintenance registry is nil")
	}
	backend, err := newInactiveM0Backend(selected)
	if err != nil {
		return nil, err
	}
	registerMaintenanceHandlers(registry, func() (maintenanceTransportBackend, error) { return backend, nil })
	return backend.Close, nil
}

func newInactiveM0Backend(selected InactiveM0Selection) (*inactiveM0Backend, error) {
	selected.Plan.Data = append([]byte(nil), selected.Plan.Data...)
	backend := &inactiveM0Backend{selected: selected}
	return backend, nil
}

func (b *inactiveM0Backend) Preflight(method string, p public.MaintenanceRequest) error {
	if p.Session.Target != (public.MaintenanceTarget{OwnerID: "provider", StoreID: b.selected.Namespace, Root: b.selected.ProjectRoot}) {
		return public.MaintenanceError("FORBIDDEN", "maintenance_owner_mismatch", method, p.OperationID, p.Session.SessionID)
	}
	return sqlite.PreflightM0Provider(b.selected.Plan, method, p)
}

func (b *inactiveM0Backend) openLocked(ctx context.Context) (*sqlite.M0ProviderOwner, error) {
	if b.closed {
		return nil, errors.New("inactive maintenance backend is closed")
	}
	if b.owner == nil {
		owner, err := sqlite.OpenM0Provider(ctx, sqlite.M0ProviderSelection{DBPath: b.selected.DBPath, ProjectRoot: b.selected.ProjectRoot, Namespace: b.selected.Namespace}, b.selected.Plan)
		if err != nil {
			return nil, err
		}
		target, err := owner.Target(ctx)
		if err != nil || target != (public.MaintenanceTarget{OwnerID: "provider", StoreID: b.selected.Namespace, Root: b.selected.ProjectRoot}) {
			return nil, errors.Join(err, sqliteguard.ErrConflict, owner.Close())
		}
		b.owner = owner
	}
	return b.owner, nil
}

func (b *inactiveM0Backend) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	owner, err := b.openLocked(ctx)
	if err != nil {
		return public.MaintenanceTarget{}, err
	}
	return owner.Target(ctx)
}

func (b *inactiveM0Backend) Call(ctx context.Context, method string, p public.MaintenanceRequest, principal string) (public.MaintenanceResult, error) {
	var empty public.MaintenanceResult
	actual, authorized := localOperatorPrincipal()
	if !authorized {
		return empty, public.MaintenanceError("UNAUTHORIZED", "maintenance_operator_required", method, p.OperationID, p.Session.SessionID)
	}
	if principal != actual || p.Session.PrincipalID != actual {
		return empty, public.MaintenanceError("FORBIDDEN", "maintenance_principal_mismatch", method, p.OperationID, p.Session.SessionID)
	}
	if err := b.Preflight(method, p); err != nil {
		return empty, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	owner, err := b.openLocked(ctx)
	if err != nil {
		return empty, err
	}
	switch method {
	case public.MethodMaintenanceSessionState:
		if p.Prepare {
			result, err := owner.Prepare(ctx, p)
			// State preparation publishes the newly inspected plan commitment.
			result.Session.Plan.Digest = result.Payload.Digest
			return result, err
		}
		if p.OperationID != "" {
			return owner.ReadSession(ctx, p)
		}
		result, err := owner.ReadM0Views(ctx, p)
		if result.Phase == "legacy" {
			result.Phase = "available"
		}
		return result, err
	case public.MethodMaintenanceSessionBegin:
		plan, err := inactiveM0Plan(p.Payload, b.selected)
		if err != nil {
			return empty, err
		}
		session, err := owner.BeginMaintenanceSession(ctx, plan, p)
		if err != nil {
			return empty, err
		}
		return session.OriginalSessionResult(ctx, method, p)
	case public.MethodMaintenanceSessionResume:
		if err := owner.PreflightMaintenance(method, p); err != nil {
			return empty, err
		}
		session, err := owner.ResumeSession(ctx, p)
		if err != nil {
			return empty, err
		}
		return session.OriginalSessionResult(ctx, method, p)
	case public.MethodMaintenanceSourceInventory:
		return owner.ReadInventory(ctx, p)
	case public.MethodMaintenanceSnapshot:
		if p.ArtifactID != "" {
			return owner.ReadRetainedArtifact(ctx, p)
		}
	}
	session, err := owner.CurrentSession(ctx, p.Session)
	if err != nil {
		return empty, err
	}
	return session.Execute(ctx, method, p)
}

// inactiveM0Plan projects the provider-local plan already validated by P07.
// This is not another decoder/format: P07 remains the strict support boundary.
func inactiveM0Plan(payload public.MaintenancePayload, selected InactiveM0Selection) (sqliteguard.Plan, error) {
	var local struct {
		MigrationID       string `json:"migration_id"`
		SourceFingerprint string `json:"source_fingerprint"`
		Mappings          []struct {
			SourceIdentity       string `json:"source_identity"`
			SourceRoot           string `json:"source_root"`
			DestinationNamespace string `json:"destination_namespace"`
			DestinationRoot      string `json:"destination_root"`
		} `json:"mappings"`
	}
	if err := json.Unmarshal(payload.Data, &local); err != nil {
		return sqliteguard.Plan{}, err
	}
	mappings := make([]sqliteguard.Mapping, 0, len(local.Mappings))
	for _, m := range local.Mappings {
		mappings = append(mappings, sqliteguard.Mapping{SourceIdentity: m.SourceIdentity, SourceRoot: m.SourceRoot, ProviderNamespace: m.DestinationNamespace, RepoRoot: m.DestinationRoot})
	}
	digest, err := sqliteguard.MappingDigest(mappings)
	return sqliteguard.Plan{ID: local.MigrationID, SourceFingerprint: local.SourceFingerprint, MappingDigest: digest, ProviderNamespace: selected.Namespace, RepoRoot: selected.ProjectRoot, Mappings: mappings}, err
}

func (b *inactiveM0Backend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	if b.owner != nil {
		return b.owner.Close()
	}
	return nil
}
