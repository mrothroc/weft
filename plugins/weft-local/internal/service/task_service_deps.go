package service

import (
	"context"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

type CRUDStore struct {
	Store storage.TaskStore
}

type LifecyclePorts struct {
	LifecycleStore storage.TaskLifecycleStore
	AgentStore     storage.AgentStore
}

// TransactionalTaskProgressStore keeps audit insertion and claim validation atomic.
type TransactionalTaskProgressStore interface {
	storage.TaskProgressStore
	WithTx(context.Context, func(storage.Store) error) error
}

type AuditPorts struct {
	StatusLog storage.StatusLogStore
	Progress  TransactionalTaskProgressStore
	WorkLog   storage.WorkLogStore
}

type ProcessPorts struct {
	ProjectStore       storage.ProjectStore
	JourneyStore       storage.JourneyStore
	EpicStore          storage.EpicStore
	DefaultBacklog     storage.DefaultBacklogEnsurer
	StateMachine       StateMachine
	Orchestrator       Orchestrator
	ProcessResolver    *process.ProcessResolver
	BatchProcessLookup BatchProcessLookup
	PrerequisitePolicy PrerequisitePolicy
}

type SessionPorts struct {
	WorkSessions *WorkSessionService
}

// ClaimPolicyPorts contains evidence readers used only by claim-time policy.
// Keeping the authorship reader narrow prevents TaskService from treating the
// full storage surface as an implicit policy dependency.
type ClaimPolicyPorts struct {
	DesignAuthors taskpolicy.DesignAuthorReader
}

type TaskServiceDeps struct {
	Dependencies TaskDependencyReader
	CRUD         CRUDStore
	Lifecycle    LifecyclePorts
	Audit        AuditPorts
	Process      ProcessPorts
	Session      SessionPorts
	Claim        ClaimPolicyPorts
}

// DepsFromFullStore wires TaskServiceDeps from the full plugin storage
// surface. storage.Store statically embeds every assigned sub-interface, so
// this helper performs no runtime probing for those.
//
// DefaultBacklog is the one optional capability: EnsureDefaultBacklog is a
// local-SQL primitive (deterministic explicit-id inserts) that lives on
// SQLiteStore/txStore/lazyStore but is intentionally NOT part of storage.Store,
// because the RPC StorageAdapter cannot honor its deterministic-id contract
// (server-side create mints its own id). It is wired via a type assertion so a
// store that provides it gets default-Backlog resolution and one that does not
// falls back to the previous behavior.
func DepsFromFullStore(store storage.Store) TaskServiceDeps {
	if store == nil {
		return TaskServiceDeps{}
	}
	deps := TaskServiceDeps{
		Dependencies: store,
		CRUD: CRUDStore{
			Store: store,
		},
		Lifecycle: LifecyclePorts{
			LifecycleStore: store,
			AgentStore:     store,
		},
		Audit: AuditPorts{
			StatusLog: store,
			Progress:  store,
			WorkLog:   store,
		},
		Process: ProcessPorts{
			ProjectStore: store,
			JourneyStore: store,
			EpicStore:    store,
		},
		Claim: ClaimPolicyPorts{
			DesignAuthors: store,
		},
	}
	if ensurer, ok := store.(storage.DefaultBacklogEnsurer); ok {
		deps.Process.DefaultBacklog = ensurer
	}
	return deps
}
