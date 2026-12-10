package entity

import "context"

// Capabilities advertises which operations a provider supports for a
// specific Kind. Callers consult Capabilities before dispatching so they
// can fail fast with ErrProviderUnavailable when an unsupported
// op is requested.
//
// A false flag means the provider returns ErrProviderUnavailable for that
// operation on the given Kind. A true flag means the operation is
// implemented (it may still return other errors for invalid input).
type Capabilities struct {
	Create      bool `json:"create"`
	Get         bool `json:"get"`
	List        bool `json:"list"`
	Update      bool `json:"update"`
	Delete      bool `json:"delete"`
	BatchUpdate bool `json:"batch_update"`
	Action      bool `json:"action"`
	Lifecycle   bool `json:"lifecycle"`
	History     bool `json:"history"`
	Validate    bool `json:"validate"`
}

// Provider is the interface a plugin or host-side adapter implements to
// back one or more Kinds. All methods return errors wrapping one of the
// sentinels re-exported by this package.
//
// Implementation contract:
//
//   - Kinds returns the deterministic list of Kinds this Provider backs.
//     The list MUST NOT change for the lifetime of the Provider instance.
//   - Capabilities(kind) returns the operation set this Provider
//     supports for kind. If kind is not in Kinds, Capabilities returns
//     the zero value (all flags false).
//   - Methods MUST honor context cancellation: when ctx is cancelled,
//     return ctx.Err() wrapped or directly.
//   - Methods MUST validate Ref.Kind against Kinds and return
//     ErrInvalid for unknown kinds.
//   - Methods that mutate state must be safe for concurrent invocation;
//     OCC is provided via IfMatchVersion on UpdateOp and LifecycleOp.
//
// Implementations may be in-process (Go interface satisfaction directly)
// or out-of-process (the implementation behind a plugin protocol).
// Out-of-process implementations are responsible for marshalling the
// op values to JSON and back; the contract types are JSON-stable
// by construction.
type Provider interface {
	// Kinds returns the list of Kinds this Provider supports.
	Kinds() []Kind

	// Capabilities reports the supported operations for kind. Returns
	// the zero value when kind is unknown.
	Capabilities(kind Kind) Capabilities

	// Create persists a new entity per op.Data and returns the resulting
	// Record (including any provider-assigned ID and Version).
	Create(ctx context.Context, op CreateOp) (Record, error)

	// Get returns the entity identified by op.Ref.
	Get(ctx context.Context, op GetOp) (Record, error)

	// List returns entities of op.Kind matching op.Filter and bounded by
	// op.Page. The returned slice may be empty; nil is never returned
	// alongside a nil error.
	List(ctx context.Context, op ListOp) ([]Record, error)

	// Update applies op.Data to the entity identified by op.Ref and
	// returns the post-update Record. OCC is enforced via
	// op.IfMatchVersion.
	Update(ctx context.Context, op UpdateOp) (Record, error)

	// Delete removes the entity identified by op.Ref.
	Delete(ctx context.Context, op DeleteOp) error

	// BatchUpdate applies op.Data to every entity matching op.Filter
	// and returns the count of affected entities. op.Filter MUST contain
	// at least one predicate; providers return ErrInvalid otherwise.
	BatchUpdate(ctx context.Context, op BatchUpdateOp) (int, error)

	// Transition advances the entity's lifecycle. Providers without the
	// Lifecycle capability for op.Ref.Kind return
	// ErrProviderUnavailable.
	Transition(ctx context.Context, op LifecycleOp) (Record, error)

	// History returns the lifecycle audit trail for ref. Providers
	// without the History capability for ref.Kind return
	// ErrProviderUnavailable.
	History(ctx context.Context, ref Ref) ([]Transition, error)
}

// ActionProvider is the optional extension for plugin-defined operations
// that do not fit the closed CRUD or lifecycle method set. A provider that
// advertises Capabilities.Action for a Kind should also satisfy this
// interface for that Kind.
type ActionProvider interface {
	Action(ctx context.Context, op ActionOp) (ActionResult, error)
}
