package entityservice

import (
	"context"
	"fmt"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/registry"
)

// Service is the host-side facade that routes entity operations to the
// active Provider in a DomainRegistry. See the package doc for the full
// contract.
//
// Every dispatch method enforces two pre-dispatch checks before
// forwarding the op to the Provider:
//
//  1. Provider lookup: if no Provider is registered for op.Kind (or
//     op.Ref.Kind for ops that reference an existing entity), return an
//     error wrapping ErrProviderUnavailable.
//
//  2. Capability check: if the resolved Provider's Capabilities for the
//     Kind do not advertise the op, return an error wrapping
//     entity.ErrServiceUnavailable WITHOUT invoking the Provider.
//
// On success, the Provider's return value is forwarded verbatim. The
// facade does not interpret or rewrite Provider-returned sentinels.
type Service interface {
	// Create persists a new entity per op.Data and returns the resulting
	// Record. Capability flag: Capabilities.Create.
	Create(ctx context.Context, op entity.CreateOp) (entity.Record, error)

	// Get returns the entity identified by op.Ref. Capability flag:
	// Capabilities.Get.
	Get(ctx context.Context, op entity.GetOp) (entity.Record, error)

	// List returns entities matching op.Filter bounded by op.Page.
	// Capability flag: Capabilities.List.
	List(ctx context.Context, op entity.ListOp) ([]entity.Record, error)

	// Update applies op.Data to the entity identified by op.Ref and
	// returns the post-update Record. Capability flag: Capabilities.Update.
	Update(ctx context.Context, op entity.UpdateOp) (entity.Record, error)

	// Delete removes the entity identified by op.Ref. Capability flag:
	// Capabilities.Delete.
	Delete(ctx context.Context, op entity.DeleteOp) error

	// BatchUpdate applies op.Data to every entity matching op.Filter and
	// returns the count of affected entities. Capability flag:
	// Capabilities.BatchUpdate.
	BatchUpdate(ctx context.Context, op entity.BatchUpdateOp) (int, error)

	// Transition advances the entity's lifecycle to op.Stage. Capability
	// flag: Capabilities.Lifecycle.
	Transition(ctx context.Context, op entity.LifecycleOp) (entity.Record, error)

	// History returns the lifecycle audit trail for ref. Capability flag:
	// Capabilities.History.
	History(ctx context.Context, ref entity.Ref) ([]entity.Transition, error)

	// Capabilities returns the Capabilities advertised by the Provider
	// backing kind. Returns the zero value when no Provider is registered
	// for kind. This is a query, not a dispatch — no error is returned.
	Capabilities(kind entity.Kind) entity.Capabilities

	// Kinds returns the sorted list of every Kind backed by some
	// Provider in the underlying registry. Returns an empty slice when
	// the underlying registry is nil or empty.
	Kinds() []entity.Kind
}

// New constructs a Service backed by reg.
//
// A nil reg is treated as an empty registry: every dispatch method
// returns an error wrapping ErrProviderUnavailable, Capabilities returns
// the zero value, and Kinds returns an empty slice. This matches the
// nil-safety semantics of core/registry.DomainRegistry itself and the
// initial walking-skeleton state in which the host constructs an empty
// registry by default.
func New(reg *registry.DomainRegistry) Service {
	return &facade{reg: reg}
}

// facade is the concrete Service implementation. It holds the
// DomainRegistry snapshot and routes every operation through it.
type facade struct {
	reg *registry.DomainRegistry
}

// providerUnavailableErr constructs an error wrapping ErrProviderUnavailable
// (which itself wraps entity.ErrServiceUnavailable). Used ONLY when no
// Provider is registered for the requested Kind.
func providerUnavailableErr(kind entity.Kind, opName string) error {
	return fmt.Errorf("entityservice: %s on kind %q: %w", opName, kind, ErrProviderUnavailable)
}

// capabilityUnavailableErr constructs an error wrapping
// entity.ErrServiceUnavailable WITHOUT wrapping ErrProviderUnavailable.
// Used when a Provider exists for the Kind but its Capabilities flag for
// the op is false.
func capabilityUnavailableErr(kind entity.Kind, opName string) error {
	return fmt.Errorf("entityservice: %s on kind %q: capability unavailable: %w", opName, kind, entity.ErrServiceUnavailable)
}

// resolve looks up the Provider for kind and verifies hasCap reports the
// op as supported. Returns (provider, nil) on success.
//
// Failure paths:
//   - no Provider registered for kind: returns (nil, err) where
//     errors.Is(err, ErrProviderUnavailable) is true.
//   - Provider exists but hasCap returns false: returns (nil, err) where
//     errors.Is(err, entity.ErrServiceUnavailable) is true and
//     errors.Is(err, ErrProviderUnavailable) is false.
//
// resolve never invokes any Provider method other than Capabilities; the
// fail-fast on the capability path is a strict pre-dispatch guarantee.
func (f *facade) resolve(kind entity.Kind, opName string, hasCap func(entity.Capabilities) bool) (entity.Provider, error) {
	p, ok := f.reg.ProviderFor(kind)
	if !ok {
		return nil, providerUnavailableErr(kind, opName)
	}
	if !hasCap(p.Capabilities(kind)) {
		return nil, capabilityUnavailableErr(kind, opName)
	}
	return p, nil
}

// Create implements Service.
func (f *facade) Create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	p, err := f.resolve(op.Kind, "Create", func(c entity.Capabilities) bool { return c.Create })
	if err != nil {
		return entity.Record{}, err
	}
	return p.Create(ctx, op)
}

// Get implements Service.
func (f *facade) Get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	p, err := f.resolve(op.Ref.Kind, "Get", func(c entity.Capabilities) bool { return c.Get })
	if err != nil {
		return entity.Record{}, err
	}
	return p.Get(ctx, op)
}

// List implements Service.
func (f *facade) List(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	p, err := f.resolve(op.Kind, "List", func(c entity.Capabilities) bool { return c.List })
	if err != nil {
		return nil, err
	}
	return p.List(ctx, op)
}

// Update implements Service.
func (f *facade) Update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	p, err := f.resolve(op.Ref.Kind, "Update", func(c entity.Capabilities) bool { return c.Update })
	if err != nil {
		return entity.Record{}, err
	}
	return p.Update(ctx, op)
}

// Delete implements Service.
func (f *facade) Delete(ctx context.Context, op entity.DeleteOp) error {
	p, err := f.resolve(op.Ref.Kind, "Delete", func(c entity.Capabilities) bool { return c.Delete })
	if err != nil {
		return err
	}
	return p.Delete(ctx, op)
}

// BatchUpdate implements Service.
func (f *facade) BatchUpdate(ctx context.Context, op entity.BatchUpdateOp) (int, error) {
	p, err := f.resolve(op.Kind, "BatchUpdate", func(c entity.Capabilities) bool { return c.BatchUpdate })
	if err != nil {
		return 0, err
	}
	return p.BatchUpdate(ctx, op)
}

// Transition implements Service.
func (f *facade) Transition(ctx context.Context, op entity.LifecycleOp) (entity.Record, error) {
	p, err := f.resolve(op.Ref.Kind, "Transition", func(c entity.Capabilities) bool { return c.Lifecycle })
	if err != nil {
		return entity.Record{}, err
	}
	return p.Transition(ctx, op)
}

// History implements Service.
func (f *facade) History(ctx context.Context, ref entity.Ref) ([]entity.Transition, error) {
	p, err := f.resolve(ref.Kind, "History", func(c entity.Capabilities) bool { return c.History })
	if err != nil {
		return nil, err
	}
	return p.History(ctx, ref)
}

// Capabilities implements Service.
func (f *facade) Capabilities(kind entity.Kind) entity.Capabilities {
	p, ok := f.reg.ProviderFor(kind)
	if !ok {
		return entity.Capabilities{}
	}
	return p.Capabilities(kind)
}

// Kinds implements Service. Delegates to DomainRegistry.Kinds (which is
// nil-safe and returns a fresh slice on every call).
func (f *facade) Kinds() []entity.Kind {
	return f.reg.Kinds()
}
