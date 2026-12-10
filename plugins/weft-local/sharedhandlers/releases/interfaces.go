package releases

import "context"

// ReleaseStore is the minimal persistence surface the shared release
// handler depends on. Each method maps 1:1 to an op exposed by Handler
// (Create, Get, Update, List, Delete, Archive, Unarchive). Keeping the
// surface narrow lets adapters in each repo stay small and lets the
// OSS surface stay stable for v1.
//
// Cloud (BFFStore in pkg/storage/bff/openapi_releases.go) and local
// (releaseStore in internal/storage/store.go) each already implement
// these operations natively; the adapters are pure type translation.
//
// Archive + Unarchive intentionally map to UpdateRelease(Status=...) at
// the storage layer in both modes today — the shared handler enforces
// the status convention so a single rule applies regardless of which
// storage backend is wired.
type ReleaseStore interface {
	CreateRelease(ctx context.Context, params CreateParams) (*Release, error)
	GetRelease(ctx context.Context, id string) (*Release, error)
	UpdateRelease(ctx context.Context, params UpdateParams) (*Release, error)
	ListReleases(ctx context.Context, filter ListFilter) ([]*Release, error)
	DeleteRelease(ctx context.Context, id string) error
}

// ReleaseDependencyStore is the optional narrow persistence surface for
// release-to-release dependency operations. Wired only when the host
// supports release dependencies (cloud + local both do today). Handler
// methods that need this store check `Handler.DepStore != nil` and
// return a wrapped ErrInvalid when it is nil so callers see a clear
// "dependencies not configured" error rather than a nil-pointer panic.
//
// IDs are kept as strings at the shared-handler boundary. Cloud's
// CreateReleaseDependency uses int64 dependent/blocking IDs natively;
// the cloud adapter parses and re-emits those at the boundary so the
// shared envelope stays uniform regardless of which mode is wired.
//
// CreateReleaseDependency MUST distinguish a fresh insert from an
// idempotent "edge already existed" return via the `created` bool —
// the handler propagates this into AddDepResult.Created so the MCP
// guidance layer can render different messages for new-edge vs
// already-existed (see types.go::AddDepResult). Contract:
//
//	On a fresh insert:           return (newDep, true, nil)
//	On an already-existing edge: return (existingDep, false, nil)
//	On any other failure:        return (nil, false, err)
//
// Adapters that cannot honestly distinguish (e.g. a conflict followed
// by a lookup race where the existing row cannot be found) MUST return
// (nil, false, err) rather than fabricate either branch. Returning
// (nil, false, nil) is a contract violation; the handler defends
// against it but adapters must not rely on the defense.
//
// An earlier change closes a follow-up from a prior release:
// previously the handler hardcoded Created=true on every successful
// return, which would have produced incorrect MCP guidance once any
// adapter was taught to recover from already-exists.
type ReleaseDependencyStore interface {
	CreateReleaseDependency(ctx context.Context, params CreateDependencyParams) (*ReleaseDependency, bool, error)
	ListReleaseDependencies(ctx context.Context, params ListDependenciesParams) ([]*ReleaseDependency, error)
	DeleteReleaseDependency(ctx context.Context, params DeleteDependencyParams) error
}

// Note: the LabelParser interface and DefaultLabelParser type were
// removed in an earlier refactor. Nothing ever wired a
// parser onto Handler — every caller pre-parses raw label strings via
// the package-level ParseLabels function at the dispatch layer and
// passes []string into CreateParams / UpdateParams. The Handler's
// Create + Update ops re-validate each label via ValidateLabel so
// storage invariants hold regardless of caller hygiene. If a future
// host needs custom parsing, expose a new dispatch-layer hook rather
// than re-introducing handler-state coupling.
