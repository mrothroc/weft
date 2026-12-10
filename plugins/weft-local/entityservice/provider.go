package entityservice

import (
	"context"
	"fmt"
	"sort"
	"time"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
)

// Kind constants for the entity kinds this Provider backs. Exported so
// callers and tests can reference the canonical names without typos.
const (
	KindProject           entity.Kind = "project"
	KindEpic              entity.Kind = "epic"
	KindJourney           entity.Kind = "journey"
	KindRelease           entity.Kind = "release"
	KindTask              entity.Kind = "task"
	KindDesign            entity.Kind = "design"
	KindReviewResult      entity.Kind = "review_result"
	KindDecision          entity.Kind = "decision"
	KindTaskDependency    entity.Kind = "task_dependency"
	KindReleaseDependency entity.Kind = "release_dependency"
	KindStatusLog         entity.Kind = "status_log"
)

// kindAdapter is the per-kind translation contract between the neutral
// entity.Provider methods and the typed weft-local service layer.
//
// Each adapter file in this package (projects.go, tasks.go, etc.)
// constructs a kindAdapter and registers it in the Provider's dispatch
// table at construction. Methods that are not supported by the kind
// (e.g. lifecycle on append-only audit kinds) return
// apperrors.ErrServiceUnavailable; the Capabilities flag for that op
// MUST also be false so the host facade fails fast before invoking the
// method.
type kindAdapter struct {
	// capabilities advertises which ops this adapter supports. The host
	// facade in internal/entityservice checks these flags before
	// dispatching. The adapter's own implementations also defensively
	// return apperrors.ErrServiceUnavailable for unsupported ops in case
	// the adapter is invoked directly (e.g. from a test).
	capabilities entity.Capabilities

	create      func(ctx context.Context, op entity.CreateOp) (entity.Record, error)
	get         func(ctx context.Context, op entity.GetOp) (entity.Record, error)
	list        func(ctx context.Context, op entity.ListOp) ([]entity.Record, error)
	update      func(ctx context.Context, op entity.UpdateOp) (entity.Record, error)
	delete      func(ctx context.Context, op entity.DeleteOp) error
	batchUpdate func(ctx context.Context, op entity.BatchUpdateOp) (int, error)
	transition  func(ctx context.Context, op entity.LifecycleOp) (entity.Record, error)
	history     func(ctx context.Context, ref entity.Ref) ([]entity.Transition, error)
	validate    func(ctx context.Context, op entity.ValidationOp) (entity.ValidationResult, error)
}

// Provider implements entity.Provider for the weft-local plugin. It
// holds a per-kind dispatch table (kindAdapter) and routes incoming
// neutral operations to the corresponding typed service call.
//
// Construct with NewProvider; Provider has no zero-value semantics.
type Provider struct {
	kinds    []entity.Kind
	adapters map[entity.Kind]*kindAdapter
}

// kinds returns a defensive copy of the sorted Kind list this Provider
// backs. The list is computed once at construction.
func (p *Provider) Kinds() []entity.Kind {
	out := make([]entity.Kind, len(p.kinds))
	copy(out, p.kinds)
	return out
}

// Capabilities reports the supported ops for kind. Returns the zero value
// when kind is unknown (matching the entity.Provider contract).
func (p *Provider) Capabilities(kind entity.Kind) entity.Capabilities {
	if a, ok := p.adapters[kind]; ok {
		return a.capabilities
	}
	return entity.Capabilities{}
}

// adapterFor returns the kindAdapter for kind plus an unsupported-kind
// error when no adapter is registered. The error wraps apperrors.ErrInvalid
// to match the entity.Provider contract for unknown Kinds.
func (p *Provider) adapterFor(kind entity.Kind, opName string) (*kindAdapter, error) {
	a, ok := p.adapters[kind]
	if !ok {
		return nil, fmt.Errorf("entityservice: %s: unknown kind %q: %w", opName, kind, apperrors.ErrInvalid)
	}
	return a, nil
}

// Create dispatches to the adapter's create func. Returns
// apperrors.ErrServiceUnavailable when the adapter does not implement
// create (defensive — the host facade should have rejected this).
func (p *Provider) Create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	a, err := p.adapterFor(op.Kind, "Create")
	if err != nil {
		return entity.Record{}, err
	}
	if a.create == nil {
		return entity.Record{}, capUnsupported(op.Kind, "Create")
	}
	return a.create(ctx, op)
}

// Get dispatches to the adapter's get func.
func (p *Provider) Get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	a, err := p.adapterFor(op.Ref.Kind, "Get")
	if err != nil {
		return entity.Record{}, err
	}
	if a.get == nil {
		return entity.Record{}, capUnsupported(op.Ref.Kind, "Get")
	}
	return a.get(ctx, op)
}

// List dispatches to the adapter's list func.
func (p *Provider) List(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	a, err := p.adapterFor(op.Kind, "List")
	if err != nil {
		return nil, err
	}
	if a.list == nil {
		return nil, capUnsupported(op.Kind, "List")
	}
	return a.list(ctx, op)
}

// Update dispatches to the adapter's update func.
func (p *Provider) Update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	a, err := p.adapterFor(op.Ref.Kind, "Update")
	if err != nil {
		return entity.Record{}, err
	}
	if a.update == nil {
		return entity.Record{}, capUnsupported(op.Ref.Kind, "Update")
	}
	return a.update(ctx, op)
}

// Delete dispatches to the adapter's delete func.
func (p *Provider) Delete(ctx context.Context, op entity.DeleteOp) error {
	a, err := p.adapterFor(op.Ref.Kind, "Delete")
	if err != nil {
		return err
	}
	if a.delete == nil {
		return capUnsupported(op.Ref.Kind, "Delete")
	}
	return a.delete(ctx, op)
}

// BatchUpdate dispatches to the adapter's batchUpdate func.
func (p *Provider) BatchUpdate(ctx context.Context, op entity.BatchUpdateOp) (int, error) {
	a, err := p.adapterFor(op.Kind, "BatchUpdate")
	if err != nil {
		return 0, err
	}
	if a.batchUpdate == nil {
		return 0, capUnsupported(op.Kind, "BatchUpdate")
	}
	return a.batchUpdate(ctx, op)
}

// Transition dispatches to the adapter's transition func.
func (p *Provider) Transition(ctx context.Context, op entity.LifecycleOp) (entity.Record, error) {
	a, err := p.adapterFor(op.Ref.Kind, "Transition")
	if err != nil {
		return entity.Record{}, err
	}
	if a.transition == nil {
		return entity.Record{}, capUnsupported(op.Ref.Kind, "Transition")
	}
	return a.transition(ctx, op)
}

// History dispatches to the adapter's history func.
func (p *Provider) History(ctx context.Context, ref entity.Ref) ([]entity.Transition, error) {
	a, err := p.adapterFor(ref.Kind, "History")
	if err != nil {
		return nil, err
	}
	if a.history == nil {
		return nil, capUnsupported(ref.Kind, "History")
	}
	return a.history(ctx, ref)
}

// Validate dispatches to the adapter's validate func. Providers that do not
// advertise Capabilities.Validate for a kind return ErrServiceUnavailable.
func (p *Provider) Validate(ctx context.Context, op entity.ValidationOp) (entity.ValidationResult, error) {
	kind := op.Kind
	if kind == "" {
		kind = op.Ref.Kind
	}
	a, err := p.adapterFor(kind, "Validate")
	if err != nil {
		return entity.ValidationResult{}, err
	}
	if a.validate == nil {
		return entity.ValidationResult{}, capUnsupported(kind, "Validate")
	}
	return a.validate(ctx, op)
}

// capUnsupported builds the standard "capability unavailable" error for
// the cases where an adapter is invoked directly for an op it does not
// implement.
func capUnsupported(kind entity.Kind, opName string) error {
	return fmt.Errorf("entityservice: %s on kind %q: capability unavailable: %w", opName, kind, apperrors.ErrServiceUnavailable)
}

// build finalizes the Provider after all adapters are registered. It
// computes the sorted Kind list (defensive copy returned by Kinds).
func (p *Provider) build() {
	out := make([]entity.Kind, 0, len(p.adapters))
	for k := range p.adapters {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	p.kinds = out
}

// occToken renders t as the opaque OCC token used in entity.Record.Version.
// Empty t yields an empty string (no OCC echo).
func occToken(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	// timefmt-format-allow: opaque OCC/version token for entity.Record.Version; round-tripped through parseOCCToken, never a lexically ordered column
	return t.UTC().Format(time.RFC3339Nano)
}

// parseOCCToken parses an opaque OCC token produced by occToken back to
// the time.Time the service layer's ExpectedUpdatedAt expects. Empty
// token returns (nil, nil) meaning "no OCC check". A malformed non-empty
// token returns apperrors.ErrInvalid so callers can distinguish
// "client supplied garbage" from "client supplied nothing".
func parseOCCToken(token string) (*time.Time, error) {
	if token == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, token)
	if err != nil {
		return nil, errInvalidf("malformed if_match_version %q", token)
	}
	t = t.UTC()
	return &t, nil
}
