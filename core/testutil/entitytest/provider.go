// Package entitytest provides a neutral, in-memory entity.Provider fake
// for host and core tests. It is the seed of the neutral fake family
// that replaces test imports of concrete plugin internals: tests
// configure kinds, capabilities, and seed records through an option
// struct instead of depending on any domain vocabulary.
//
// Behavior contract:
//
//   - Operations on a Kind the provider does not declare return
//     entity.ErrInvalid (per the entity.Provider contract).
//   - Operations whose capability flag is disabled for the Kind return
//     entity.ErrServiceUnavailable, mirroring how callers experience a
//     real provider that does not advertise the operation.
//   - Enabled operations behave as a small in-memory store: Create/Get/
//     List/Update/Delete/BatchUpdate/Transition/History all work, with
//     OCC enforced via IfMatchVersion and lifecycle changes recorded as
//     entity.Transition audit entries.
//   - List pagination cursors and sort orders are NOT implemented; the
//     fake fails loudly with entity.ErrInvalid rather than silently
//     returning unsorted data.
//
// New is deliberately permissive about the configured Kinds (nil, empty
// strings, duplicates are all accepted) so registry-validation tests can
// construct intentionally invalid providers.
package entitytest

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"strconv"
	"sync"
	"time"

	"wefthq.dev/weft/core/entity"
)

// Config configures a Provider. The zero value is a provider with no
// kinds, no capabilities, and no records.
type Config struct {
	// Kinds lists the kinds the provider advertises, verbatim and in
	// order. No validation is applied; registry tests rely on being able
	// to declare empty or duplicate kinds.
	Kinds []entity.Kind

	// Capabilities applies to every kind in Kinds unless overridden in
	// CapabilitiesByKind.
	Capabilities entity.Capabilities

	// CapabilitiesByKind replaces (not merges with) Capabilities for the
	// listed kinds.
	CapabilitiesByKind map[entity.Kind]entity.Capabilities

	// Records pre-seeds the store. Each record must carry its Ref.
	Records []entity.Record
}

// Provider is an in-memory entity.Provider fake. Safe for concurrent use.
type Provider struct {
	mu      sync.Mutex
	cfg     Config
	records map[entity.Ref]entity.Record
	order   []entity.Ref
	history map[entity.Ref][]entity.Transition
	seq     int
}

// Compile-time guarantee the fake satisfies the full contract.
var _ entity.Provider = (*Provider)(nil)

// New returns a Provider configured by cfg.
func New(cfg Config) *Provider {
	p := &Provider{
		cfg:     cfg,
		records: map[entity.Ref]entity.Record{},
		history: map[entity.Ref][]entity.Transition{},
	}
	for _, rec := range cfg.Records {
		p.Seed(rec.Ref, rec)
	}
	return p
}

// Seed stores rec at ref, overwriting any existing record. Seed bypasses
// capability gates — it is test setup, not a provider operation.
func (p *Provider) Seed(ref entity.Ref, rec entity.Record) {
	p.mu.Lock()
	defer p.mu.Unlock()
	rec.Ref = ref
	rec.Data = maps.Clone(rec.Data)
	if rec.Version == "" {
		rec.Version = p.nextVersionLocked()
	}
	now := time.Now()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = now
	}
	if _, exists := p.records[ref]; !exists {
		p.order = append(p.order, ref)
	}
	p.records[ref] = rec
}

// Kinds returns a copy of the configured kinds.
func (p *Provider) Kinds() []entity.Kind {
	out := make([]entity.Kind, len(p.cfg.Kinds))
	copy(out, p.cfg.Kinds)
	return out
}

// Capabilities returns the capability set for kind: the per-kind
// override when present, the default otherwise, and the zero value for
// undeclared kinds.
func (p *Provider) Capabilities(kind entity.Kind) entity.Capabilities {
	if !p.knowsKind(kind) {
		return entity.Capabilities{}
	}
	if caps, ok := p.cfg.CapabilitiesByKind[kind]; ok {
		return caps
	}
	return p.cfg.Capabilities
}

// Create stores a new record. The ID is taken from op.Data["id"] when it
// is a non-empty string; otherwise the provider assigns one.
func (p *Provider) Create(_ context.Context, op entity.CreateOp) (entity.Record, error) {
	if err := p.gate(op.Kind, func(c entity.Capabilities) bool { return c.Create }, "create"); err != nil {
		return entity.Record{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	id, _ := op.Data["id"].(string)
	if id == "" {
		p.seq++
		id = fmt.Sprintf("%s-%d", op.Kind, p.seq)
	}
	ref := entity.Ref{Kind: op.Kind, ID: id}
	if _, exists := p.records[ref]; exists {
		return entity.Record{}, fmt.Errorf("entitytest: %s %q already exists: %w", op.Kind, id, entity.ErrConflict)
	}
	now := time.Now()
	rec := entity.Record{
		Ref:       ref,
		Data:      maps.Clone(op.Data),
		Version:   p.nextVersionLocked(),
		CreatedAt: now,
		UpdatedAt: now,
	}
	p.records[ref] = rec
	p.order = append(p.order, ref)
	return copyRecord(rec), nil
}

// Get returns the record at op.Ref.
func (p *Provider) Get(_ context.Context, op entity.GetOp) (entity.Record, error) {
	if err := p.gate(op.Ref.Kind, func(c entity.Capabilities) bool { return c.Get }, "get"); err != nil {
		return entity.Record{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	rec, ok := p.records[op.Ref]
	if !ok {
		return entity.Record{}, notFound(op.Ref)
	}
	return copyRecord(rec), nil
}

// List returns records of op.Kind matching op.Filter in insertion order,
// bounded by op.Page.Limit. Cursor and SortBy are unsupported and return
// entity.ErrInvalid.
func (p *Provider) List(_ context.Context, op entity.ListOp) ([]entity.Record, error) {
	if err := p.gate(op.Kind, func(c entity.Capabilities) bool { return c.List }, "list"); err != nil {
		return nil, err
	}
	if op.Page.Cursor != "" || op.Page.SortBy != "" {
		return nil, fmt.Errorf("entitytest: pagination cursors and sort orders are not implemented by the fake: %w", entity.ErrInvalid)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	out := []entity.Record{}
	for _, ref := range p.order {
		if ref.Kind != op.Kind {
			continue
		}
		rec := p.records[ref]
		match, err := matchesFilter(rec, op.Filter)
		if err != nil {
			return nil, err
		}
		if !match {
			continue
		}
		out = append(out, copyRecord(rec))
		if op.Page.Limit > 0 && len(out) == op.Page.Limit {
			break
		}
	}
	return out, nil
}

// Update merges op.Data into the record at op.Ref, enforcing OCC via
// op.IfMatchVersion.
func (p *Provider) Update(_ context.Context, op entity.UpdateOp) (entity.Record, error) {
	if err := p.gate(op.Ref.Kind, func(c entity.Capabilities) bool { return c.Update }, "update"); err != nil {
		return entity.Record{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	rec, ok := p.records[op.Ref]
	if !ok {
		return entity.Record{}, notFound(op.Ref)
	}
	if op.IfMatchVersion != "" && op.IfMatchVersion != rec.Version {
		return entity.Record{}, versionConflict(op.Ref, op.IfMatchVersion, rec.Version)
	}
	p.mergeLocked(&rec, op.Data)
	p.records[op.Ref] = rec
	return copyRecord(rec), nil
}

// Delete removes the record at op.Ref.
func (p *Provider) Delete(_ context.Context, op entity.DeleteOp) error {
	if err := p.gate(op.Ref.Kind, func(c entity.Capabilities) bool { return c.Delete }, "delete"); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, ok := p.records[op.Ref]; !ok {
		return notFound(op.Ref)
	}
	delete(p.records, op.Ref)
	for i, ref := range p.order {
		if ref == op.Ref {
			p.order = append(p.order[:i], p.order[i+1:]...)
			break
		}
	}
	return nil
}

// BatchUpdate merges op.Data into every record of op.Kind matching
// op.Filter and returns the count. An empty filter is rejected with
// entity.ErrInvalid per the contract's footgun guard.
func (p *Provider) BatchUpdate(_ context.Context, op entity.BatchUpdateOp) (int, error) {
	if err := p.gate(op.Kind, func(c entity.Capabilities) bool { return c.BatchUpdate }, "batch-update"); err != nil {
		return 0, err
	}
	if op.Filter.IsEmpty() {
		return 0, fmt.Errorf("entitytest: batch update requires a non-empty filter: %w", entity.ErrInvalid)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	count := 0
	for _, ref := range p.order {
		if ref.Kind != op.Kind {
			continue
		}
		rec := p.records[ref]
		match, err := matchesFilter(rec, op.Filter)
		if err != nil {
			return 0, err
		}
		if !match {
			continue
		}
		p.mergeLocked(&rec, op.Data)
		p.records[ref] = rec
		count++
	}
	return count, nil
}

// Transition advances the record's lifecycle stage and appends an audit
// entry that History replays.
func (p *Provider) Transition(_ context.Context, op entity.LifecycleOp) (entity.Record, error) {
	if err := p.gate(op.Ref.Kind, func(c entity.Capabilities) bool { return c.Lifecycle }, "transition"); err != nil {
		return entity.Record{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	rec, ok := p.records[op.Ref]
	if !ok {
		return entity.Record{}, notFound(op.Ref)
	}
	if op.Stage == "" || op.Stage == rec.Lifecycle {
		return entity.Record{}, fmt.Errorf("entitytest: stage %q is empty or equals the current stage: %w", op.Stage, entity.ErrInvalid)
	}
	if op.IfMatchVersion != "" && op.IfMatchVersion != rec.Version {
		return entity.Record{}, versionConflict(op.Ref, op.IfMatchVersion, rec.Version)
	}
	p.history[op.Ref] = append(p.history[op.Ref], entity.Transition{
		Ref:       op.Ref,
		FromStage: rec.Lifecycle,
		ToStage:   op.Stage,
		ActorID:   op.ActorID,
		Reason:    op.Reason,
		At:        time.Now(),
	})
	rec.Lifecycle = op.Stage
	rec.Version = p.nextVersionLocked()
	rec.UpdatedAt = time.Now()
	p.records[op.Ref] = rec
	return copyRecord(rec), nil
}

// History returns a copy of the lifecycle audit trail for ref.
func (p *Provider) History(_ context.Context, ref entity.Ref) ([]entity.Transition, error) {
	if err := p.gate(ref.Kind, func(c entity.Capabilities) bool { return c.History }, "history"); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]entity.Transition, len(p.history[ref]))
	copy(out, p.history[ref])
	return out, nil
}

// gate validates the kind is declared and the capability flag enabled.
func (p *Provider) gate(kind entity.Kind, enabled func(entity.Capabilities) bool, opName string) error {
	if !p.knowsKind(kind) {
		return fmt.Errorf("entitytest: kind %q is not declared by this provider: %w", kind, entity.ErrInvalid)
	}
	if !enabled(p.Capabilities(kind)) {
		return fmt.Errorf("entitytest: %s is not enabled for kind %q: %w", opName, kind, entity.ErrServiceUnavailable)
	}
	return nil
}

func (p *Provider) knowsKind(kind entity.Kind) bool {
	for _, k := range p.cfg.Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// mergeLocked applies UpdateOp Data semantics (present keys written,
// absent keys unchanged) and bumps version + timestamp. Callers hold mu.
func (p *Provider) mergeLocked(rec *entity.Record, data map[string]any) {
	if rec.Data == nil && len(data) > 0 {
		rec.Data = map[string]any{}
	}
	for k, v := range data {
		rec.Data[k] = v
	}
	rec.Version = p.nextVersionLocked()
	rec.UpdatedAt = time.Now()
}

// nextVersionLocked returns a fresh opaque version token. Callers hold
// mu (or are inside New before the provider escapes).
func (p *Provider) nextVersionLocked() string {
	p.seq++
	return "v" + strconv.Itoa(p.seq)
}

func copyRecord(rec entity.Record) entity.Record {
	rec.Data = maps.Clone(rec.Data)
	return rec
}

func notFound(ref entity.Ref) error {
	return fmt.Errorf("entitytest: %s %q: %w", ref.Kind, ref.ID, entity.ErrNotFound)
}

func versionConflict(ref entity.Ref, want, have string) error {
	return fmt.Errorf("entitytest: %s %q version %q does not match %q: %w", ref.Kind, ref.ID, want, have, entity.ErrConflict)
}

// matchesFilter evaluates the closed predicate set against rec.Data.
func matchesFilter(rec entity.Record, filter entity.Filter) (bool, error) {
	for _, pred := range filter.Predicates {
		value, ok := rec.Data[pred.Field]
		if !ok {
			return false, nil
		}
		match, err := matchesPredicate(value, pred)
		if err != nil {
			return false, err
		}
		if !match {
			return false, nil
		}
	}
	return true, nil
}

func matchesPredicate(value any, pred entity.FieldPredicate) (bool, error) {
	switch pred.Op {
	case entity.OpEqual:
		return reflect.DeepEqual(value, pred.Value), nil
	case entity.OpNotEqual:
		return !reflect.DeepEqual(value, pred.Value), nil
	case entity.OpIn:
		rv := reflect.ValueOf(pred.Value)
		if pred.Value == nil || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) {
			return false, fmt.Errorf("entitytest: %q predicate value must be a slice: %w", pred.Op, entity.ErrInvalid)
		}
		for i := 0; i < rv.Len(); i++ {
			if reflect.DeepEqual(value, rv.Index(i).Interface()) {
				return true, nil
			}
		}
		return false, nil
	case entity.OpBefore, entity.OpAfter:
		fieldTime, okField := value.(time.Time)
		predTime, okPred := pred.Value.(time.Time)
		if !okField || !okPred {
			return false, fmt.Errorf("entitytest: %q predicate requires time.Time field and value: %w", pred.Op, entity.ErrInvalid)
		}
		if pred.Op == entity.OpBefore {
			return fieldTime.Before(predTime), nil
		}
		return fieldTime.After(predTime), nil
	default:
		return false, fmt.Errorf("entitytest: unsupported predicate op %q: %w", pred.Op, entity.ErrInvalid)
	}
}
