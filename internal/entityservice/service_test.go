package entityservice

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/registry"
)

// ---------------------------------------------------------------------
// stubProvider is a Provider whose method bodies record the call (so
// tests can prove the facade did NOT invoke them on fail-fast paths)
// and otherwise return canned Records / errors injected by the test.
//
// Kinds are intentionally neutral ("widget", "artifact") to keep this
// test file free of any domain vocabulary that future purity-lint
// tightening could flag. The expressiveness test in
// core/entity/adapters_test.go uses domain words by design; this file
// tests dispatch POLICY, not entity shape.
// ---------------------------------------------------------------------

type call struct {
	method string
	kind   entity.Kind
}

type stubProvider struct {
	mu    sync.Mutex
	kinds []entity.Kind
	caps  map[entity.Kind]entity.Capabilities
	calls []call

	createRec       entity.Record
	createErr       error
	getRec          entity.Record
	getErr          error
	listRecs        []entity.Record
	listErr         error
	updateRec       entity.Record
	updateErr       error
	deleteErr       error
	batchCount      int
	batchErr        error
	transitionRec   entity.Record
	transitionErr   error
	historyRecs     []entity.Transition
	historyErr      error
	lastSeenContext context.Context
}

func (s *stubProvider) Kinds() []entity.Kind {
	out := make([]entity.Kind, len(s.kinds))
	copy(out, s.kinds)
	return out
}

func (s *stubProvider) Capabilities(kind entity.Kind) entity.Capabilities {
	if c, ok := s.caps[kind]; ok {
		return c
	}
	return entity.Capabilities{}
}

func (s *stubProvider) record(method string, kind entity.Kind, ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call{method: method, kind: kind})
	s.lastSeenContext = ctx
}

func (s *stubProvider) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.calls)
}

func (s *stubProvider) lastContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastSeenContext
}

func (s *stubProvider) Create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	s.record("Create", op.Kind, ctx)
	return s.createRec, s.createErr
}

func (s *stubProvider) Get(ctx context.Context, op entity.GetOp) (entity.Record, error) {
	s.record("Get", op.Ref.Kind, ctx)
	return s.getRec, s.getErr
}

func (s *stubProvider) List(ctx context.Context, op entity.ListOp) ([]entity.Record, error) {
	s.record("List", op.Kind, ctx)
	return s.listRecs, s.listErr
}

func (s *stubProvider) Update(ctx context.Context, op entity.UpdateOp) (entity.Record, error) {
	s.record("Update", op.Ref.Kind, ctx)
	return s.updateRec, s.updateErr
}

func (s *stubProvider) Delete(ctx context.Context, op entity.DeleteOp) error {
	s.record("Delete", op.Ref.Kind, ctx)
	return s.deleteErr
}

func (s *stubProvider) BatchUpdate(ctx context.Context, op entity.BatchUpdateOp) (int, error) {
	s.record("BatchUpdate", op.Kind, ctx)
	return s.batchCount, s.batchErr
}

func (s *stubProvider) Transition(ctx context.Context, op entity.LifecycleOp) (entity.Record, error) {
	s.record("Transition", op.Ref.Kind, ctx)
	return s.transitionRec, s.transitionErr
}

func (s *stubProvider) History(ctx context.Context, ref entity.Ref) ([]entity.Transition, error) {
	s.record("History", ref.Kind, ctx)
	return s.historyRecs, s.historyErr
}

// Helpers for tests.

// allCapsOn returns Capabilities with every flag set.
func allCapsOn() entity.Capabilities {
	return entity.Capabilities{
		Create: true, Get: true, List: true, Update: true,
		Delete: true, BatchUpdate: true, Lifecycle: true, History: true,
	}
}

// newStub builds a stubProvider backing the given kinds with the given
// per-kind capabilities.
func newStub(kinds []entity.Kind, caps map[entity.Kind]entity.Capabilities) *stubProvider {
	return &stubProvider{kinds: kinds, caps: caps}
}

// newSvc builds a Service wired to a single stub backing the given
// kinds. allCaps controls whether the stub advertises all capabilities
// or none.
func newSvc(t *testing.T, kinds []entity.Kind, allCaps bool) (Service, *stubProvider) {
	t.Helper()
	caps := map[entity.Kind]entity.Capabilities{}
	for _, k := range kinds {
		if allCaps {
			caps[k] = allCapsOn()
		} else {
			caps[k] = entity.Capabilities{}
		}
	}
	stub := newStub(kinds, caps)
	reg, err := registry.New(registry.WithProvider(stub))
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}
	return New(reg), stub
}

// ---------------------------------------------------------------------
// Group A — Provider-unavailable path (ErrProviderUnavailable wrapping
// entity.ErrServiceUnavailable).
// ---------------------------------------------------------------------

// callEachOpExpectingErr is a helper that invokes every Service method
// against a Kind that has no Provider and asserts the returned error
// satisfies both errors.Is(err, ErrProviderUnavailable) and
// errors.Is(err, entity.ErrServiceUnavailable).
func callEachOpExpectingErr(t *testing.T, svc Service, kind entity.Kind, narrow, broad error) {
	t.Helper()
	ctx := context.Background()

	checks := []struct {
		name string
		call func() error
	}{
		{"Create", func() error { _, err := svc.Create(ctx, entity.CreateOp{Kind: kind}); return err }},
		{"Get", func() error { _, err := svc.Get(ctx, entity.GetOp{Ref: entity.Ref{Kind: kind, ID: "x"}}); return err }},
		{"List", func() error { _, err := svc.List(ctx, entity.ListOp{Kind: kind}); return err }},
		{"Update", func() error {
			_, err := svc.Update(ctx, entity.UpdateOp{Ref: entity.Ref{Kind: kind, ID: "x"}})
			return err
		}},
		{"Delete", func() error {
			return svc.Delete(ctx, entity.DeleteOp{Ref: entity.Ref{Kind: kind, ID: "x"}})
		}},
		{"BatchUpdate", func() error {
			_, err := svc.BatchUpdate(ctx, entity.BatchUpdateOp{
				Kind:   kind,
				Filter: entity.Filter{Predicates: []entity.FieldPredicate{{Field: "f", Op: entity.OpEqual, Value: 1}}},
			})
			return err
		}},
		{"Transition", func() error {
			_, err := svc.Transition(ctx, entity.LifecycleOp{Ref: entity.Ref{Kind: kind, ID: "x"}, Stage: "s"})
			return err
		}},
		{"History", func() error {
			_, err := svc.History(ctx, entity.Ref{Kind: kind, ID: "x"})
			return err
		}},
	}

	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			err := c.call()
			if err == nil {
				t.Fatalf("%s: expected error, got nil", c.name)
			}
			if narrow != nil && !errors.Is(err, narrow) {
				t.Errorf("%s: errors.Is(err, narrow)=false; err=%v", c.name, err)
			}
			if broad != nil && !errors.Is(err, broad) {
				t.Errorf("%s: errors.Is(err, broad)=false; err=%v", c.name, err)
			}
		})
	}
}

func TestProviderUnavailable_EmptyRegistry(t *testing.T) {
	reg, err := registry.New()
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}
	svc := New(reg)
	callEachOpExpectingErr(t, svc, "widget", ErrProviderUnavailable, entity.ErrServiceUnavailable)
}

func TestProviderUnavailable_NilRegistry(t *testing.T) {
	svc := New(nil)
	callEachOpExpectingErr(t, svc, "widget", ErrProviderUnavailable, entity.ErrServiceUnavailable)
}

func TestProviderUnavailable_UnknownKind(t *testing.T) {
	// Registry has "widget" but caller asks for "ghost".
	svc, _ := newSvc(t, []entity.Kind{"widget"}, true)
	callEachOpExpectingErr(t, svc, "ghost", ErrProviderUnavailable, entity.ErrServiceUnavailable)
}

// ---------------------------------------------------------------------
// Group B — Capability-unavailable path (entity.ErrServiceUnavailable
// without ErrProviderUnavailable, and Provider must NOT be invoked).
// ---------------------------------------------------------------------

func TestCapabilityUnavailable_BroadButNotNarrow(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, false)
	ctx := context.Background()

	type opInvocation struct {
		name string
		call func() error
	}
	ops := []opInvocation{
		{"Create", func() error { _, err := svc.Create(ctx, entity.CreateOp{Kind: "widget"}); return err }},
		{"Get", func() error {
			_, err := svc.Get(ctx, entity.GetOp{Ref: entity.Ref{Kind: "widget", ID: "x"}})
			return err
		}},
		{"List", func() error { _, err := svc.List(ctx, entity.ListOp{Kind: "widget"}); return err }},
		{"Update", func() error {
			_, err := svc.Update(ctx, entity.UpdateOp{Ref: entity.Ref{Kind: "widget", ID: "x"}})
			return err
		}},
		{"Delete", func() error {
			return svc.Delete(ctx, entity.DeleteOp{Ref: entity.Ref{Kind: "widget", ID: "x"}})
		}},
		{"BatchUpdate", func() error {
			_, err := svc.BatchUpdate(ctx, entity.BatchUpdateOp{
				Kind:   "widget",
				Filter: entity.Filter{Predicates: []entity.FieldPredicate{{Field: "f", Op: entity.OpEqual, Value: 1}}},
			})
			return err
		}},
		{"Transition", func() error {
			_, err := svc.Transition(ctx, entity.LifecycleOp{Ref: entity.Ref{Kind: "widget", ID: "x"}, Stage: "s"})
			return err
		}},
		{"History", func() error {
			_, err := svc.History(ctx, entity.Ref{Kind: "widget", ID: "x"})
			return err
		}},
	}

	for _, o := range ops {
		t.Run(o.name, func(t *testing.T) {
			before := stub.callCount()
			err := o.call()
			if err == nil {
				t.Fatalf("%s: expected error, got nil", o.name)
			}
			if !errors.Is(err, entity.ErrServiceUnavailable) {
				t.Errorf("%s: errors.Is(entity.ErrServiceUnavailable)=false; err=%v", o.name, err)
			}
			if errors.Is(err, ErrProviderUnavailable) {
				t.Errorf("%s: errors.Is(ErrProviderUnavailable)=true; expected false (Provider exists, capability missing); err=%v", o.name, err)
			}
			if got := stub.callCount(); got != before {
				t.Errorf("%s: stub call count changed (%d->%d); facade must NOT invoke Provider on capability-missing path", o.name, before, got)
			}
		})
	}
}

// ---------------------------------------------------------------------
// Group C — Success path: facade forwards to Provider and returns the
// Provider's return value verbatim.
// ---------------------------------------------------------------------

func TestDispatch_Create_Forwards(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.createRec = entity.Record{Ref: entity.Ref{Kind: "widget", ID: "1"}, Data: map[string]any{"k": "v"}}
	got, err := svc.Create(context.Background(), entity.CreateOp{Kind: "widget", Data: map[string]any{"input": 7}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !reflect.DeepEqual(got, stub.createRec) {
		t.Errorf("got=%+v want=%+v", got, stub.createRec)
	}
	if stub.callCount() != 1 {
		t.Errorf("expected 1 stub call, got %d", stub.callCount())
	}
}

func TestDispatch_Get_Forwards(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.getRec = entity.Record{Ref: entity.Ref{Kind: "widget", ID: "1"}, Data: map[string]any{"k": "v"}}
	got, err := svc.Get(context.Background(), entity.GetOp{Ref: entity.Ref{Kind: "widget", ID: "1"}})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !reflect.DeepEqual(got, stub.getRec) {
		t.Errorf("got=%+v want=%+v", got, stub.getRec)
	}
}

func TestDispatch_List_Forwards(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.listRecs = []entity.Record{
		{Ref: entity.Ref{Kind: "widget", ID: "1"}},
		{Ref: entity.Ref{Kind: "widget", ID: "2"}},
	}
	got, err := svc.List(context.Background(), entity.ListOp{
		Kind:   "widget",
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{{Field: "f", Op: entity.OpEqual, Value: 1}}},
		Page:   entity.Page{Limit: 50},
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Errorf("len=%d want 2", len(got))
	}
}

func TestDispatch_Update_Forwards(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.updateRec = entity.Record{Ref: entity.Ref{Kind: "widget", ID: "1"}, Version: "v2"}
	got, err := svc.Update(context.Background(), entity.UpdateOp{
		Ref:  entity.Ref{Kind: "widget", ID: "1"},
		Data: map[string]any{"x": 1},
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if got.Version != "v2" {
		t.Errorf("Version=%q want v2", got.Version)
	}
}

func TestDispatch_Delete_Forwards(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.deleteErr = nil
	err := svc.Delete(context.Background(), entity.DeleteOp{Ref: entity.Ref{Kind: "widget", ID: "1"}})
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if stub.callCount() != 1 {
		t.Errorf("expected 1 stub call, got %d", stub.callCount())
	}
}

func TestDispatch_BatchUpdate_Forwards(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.batchCount = 7
	got, err := svc.BatchUpdate(context.Background(), entity.BatchUpdateOp{
		Kind:   "widget",
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{{Field: "f", Op: entity.OpEqual, Value: 1}}},
		Data:   map[string]any{"x": 1},
	})
	if err != nil {
		t.Fatalf("BatchUpdate: %v", err)
	}
	if got != 7 {
		t.Errorf("got=%d want 7", got)
	}
}

func TestDispatch_Transition_Forwards(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.transitionRec = entity.Record{
		Ref:       entity.Ref{Kind: "widget", ID: "1"},
		Lifecycle: "ready",
	}
	got, err := svc.Transition(context.Background(), entity.LifecycleOp{
		Ref:   entity.Ref{Kind: "widget", ID: "1"},
		Stage: "ready",
	})
	if err != nil {
		t.Fatalf("Transition: %v", err)
	}
	if got.Lifecycle != "ready" {
		t.Errorf("Lifecycle=%q want ready", got.Lifecycle)
	}
}

func TestDispatch_History_Forwards(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.historyRecs = []entity.Transition{
		{Ref: entity.Ref{Kind: "widget", ID: "1"}, FromStage: "todo", ToStage: "ready"},
	}
	got, err := svc.History(context.Background(), entity.Ref{Kind: "widget", ID: "1"})
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("len=%d want 1", len(got))
	}
	if got[0].ToStage != "ready" {
		t.Errorf("ToStage=%q want ready", got[0].ToStage)
	}
}

// ---------------------------------------------------------------------
// Group D — Provider-returned sentinels round-trip unchanged. Covers
// AC's "not-found, conflict, invalid".
// ---------------------------------------------------------------------

func TestProviderError_NotFound_RoundTrips(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.getErr = fmt.Errorf("missing: %w", apperrors.ErrNotFound)
	_, err := svc.Get(context.Background(), entity.GetOp{Ref: entity.Ref{Kind: "widget", ID: "missing"}})
	if !errors.Is(err, entity.ErrNotFound) {
		t.Fatalf("errors.Is(entity.ErrNotFound)=false; err=%v", err)
	}
}

func TestProviderError_Conflict_RoundTrips(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.updateErr = fmt.Errorf("OCC mismatch: %w", apperrors.ErrConflict)
	_, err := svc.Update(context.Background(), entity.UpdateOp{Ref: entity.Ref{Kind: "widget", ID: "1"}})
	if !errors.Is(err, entity.ErrConflict) {
		t.Fatalf("errors.Is(entity.ErrConflict)=false; err=%v", err)
	}
}

func TestProviderError_Invalid_RoundTrips(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.createErr = fmt.Errorf("missing field: %w", apperrors.ErrInvalid)
	_, err := svc.Create(context.Background(), entity.CreateOp{Kind: "widget"})
	if !errors.Is(err, entity.ErrInvalid) {
		t.Fatalf("errors.Is(entity.ErrInvalid)=false; err=%v", err)
	}
}

func TestProviderError_NotFound_RoundTripsOnDelete(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.deleteErr = fmt.Errorf("missing: %w", apperrors.ErrNotFound)
	err := svc.Delete(context.Background(), entity.DeleteOp{Ref: entity.Ref{Kind: "widget", ID: "missing"}})
	if !errors.Is(err, entity.ErrNotFound) {
		t.Fatalf("errors.Is(entity.ErrNotFound)=false; err=%v", err)
	}
}

func TestProviderError_Invalid_RoundTripsOnBatchUpdate(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.batchErr = fmt.Errorf("empty filter: %w", apperrors.ErrInvalid)
	_, err := svc.BatchUpdate(context.Background(), entity.BatchUpdateOp{
		Kind:   "widget",
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{{Field: "f", Op: entity.OpEqual, Value: 1}}},
	})
	if !errors.Is(err, entity.ErrInvalid) {
		t.Fatalf("errors.Is(entity.ErrInvalid)=false; err=%v", err)
	}
}

func TestProviderError_Conflict_RoundTripsOnTransition(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	stub.transitionErr = fmt.Errorf("stale version: %w", apperrors.ErrConflict)
	_, err := svc.Transition(context.Background(), entity.LifecycleOp{
		Ref:   entity.Ref{Kind: "widget", ID: "1"},
		Stage: "ready",
	})
	if !errors.Is(err, entity.ErrConflict) {
		t.Fatalf("errors.Is(entity.ErrConflict)=false; err=%v", err)
	}
}

// ---------------------------------------------------------------------
// Group E — Read helpers (Capabilities + Kinds).
// ---------------------------------------------------------------------

func TestCapabilities_KnownKind_ReturnsProviderCaps(t *testing.T) {
	stub := newStub(
		[]entity.Kind{"widget"},
		map[entity.Kind]entity.Capabilities{"widget": {Create: true, Get: true}},
	)
	reg, err := registry.New(registry.WithProvider(stub))
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}
	svc := New(reg)
	got := svc.Capabilities("widget")
	want := entity.Capabilities{Create: true, Get: true}
	if got != want {
		t.Errorf("got=%+v want=%+v", got, want)
	}
}

func TestCapabilities_UnknownKind_ReturnsZero(t *testing.T) {
	svc, _ := newSvc(t, []entity.Kind{"widget"}, true)
	got := svc.Capabilities("ghost")
	if got != (entity.Capabilities{}) {
		t.Errorf("got=%+v want zero", got)
	}
}

func TestCapabilities_NilRegistry_ReturnsZero(t *testing.T) {
	svc := New(nil)
	if got := svc.Capabilities("widget"); got != (entity.Capabilities{}) {
		t.Errorf("got=%+v want zero", got)
	}
}

func TestKinds_EmptyRegistry_ReturnsEmpty(t *testing.T) {
	reg, err := registry.New()
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}
	svc := New(reg)
	got := svc.Kinds()
	if len(got) != 0 {
		t.Errorf("len(Kinds())=%d want 0", len(got))
	}
}

func TestKinds_NilRegistry_ReturnsEmpty(t *testing.T) {
	svc := New(nil)
	if got := svc.Kinds(); len(got) != 0 {
		t.Errorf("len(Kinds())=%d want 0", len(got))
	}
}

func TestKinds_ReturnsSortedSnapshot(t *testing.T) {
	stub := newStub(
		[]entity.Kind{"widget", "artifact"},
		map[entity.Kind]entity.Capabilities{
			"widget":   {Get: true},
			"artifact": {Get: true},
		},
	)
	reg, err := registry.New(registry.WithProvider(stub))
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}
	svc := New(reg)
	got := svc.Kinds()
	if len(got) != 2 {
		t.Fatalf("len(Kinds())=%d want 2", len(got))
	}
	if got[0] != "artifact" || got[1] != "widget" {
		t.Errorf("got=%v want [artifact widget]", got)
	}
	// Mutate the returned slice; the next call must still return the
	// original sorted snapshot (proving Kinds() returns a fresh copy,
	// inherited from DomainRegistry.Kinds() semantics).
	got[0] = "mutated"
	again := svc.Kinds()
	if again[0] != "artifact" {
		t.Errorf("mutation leaked into registry: %v", again)
	}
}

// ---------------------------------------------------------------------
// Group F — Payload round-trip neutrality. A map[string]any payload
// with mixed value types must reach the Provider unchanged AND the
// Provider's Record.Data must flow back to the caller unchanged.
// ---------------------------------------------------------------------

func TestPayload_RoundTrip(t *testing.T) {
	when := time.Date(2026, 5, 21, 9, 0, 0, 0, time.UTC)
	in := map[string]any{
		"string":  "hello",
		"int":     7,
		"time":    when,
		"slice":   []any{"a", "b", "c"},
		"nested":  map[string]any{"inner": 42},
		"boolean": true,
	}

	// Capture what the Provider sees.
	var seen entity.CreateOp
	caps := map[entity.Kind]entity.Capabilities{"widget": allCapsOn()}
	stub := &capturingStub{stubProvider: stubProvider{kinds: []entity.Kind{"widget"}, caps: caps}, seen: &seen}
	stub.createRec = entity.Record{
		Ref:  entity.Ref{Kind: "widget", ID: "1"},
		Data: in, // Echo back the same map.
	}
	reg, err := registry.New(registry.WithProvider(stub))
	if err != nil {
		t.Fatalf("registry.New: %v", err)
	}
	svc := New(reg)

	rec, err := svc.Create(context.Background(), entity.CreateOp{Kind: "widget", Data: in})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Forward direction: facade forwarded data verbatim.
	if !reflect.DeepEqual(seen.Data, in) {
		t.Errorf("forward data mismatch:\n got=%#v\nwant=%#v", seen.Data, in)
	}
	// Return direction: provider's record came back verbatim.
	if !reflect.DeepEqual(rec.Data, in) {
		t.Errorf("return data mismatch:\n got=%#v\nwant=%#v", rec.Data, in)
	}
}

// capturingStub wraps stubProvider to record the exact CreateOp seen.
type capturingStub struct {
	stubProvider
	seen *entity.CreateOp
}

func (c *capturingStub) Create(ctx context.Context, op entity.CreateOp) (entity.Record, error) {
	*c.seen = op
	return c.stubProvider.Create(ctx, op)
}

// ---------------------------------------------------------------------
// Group G — Context propagation. The facade must NOT swap or wrap the
// caller's context.
// ---------------------------------------------------------------------

type ctxKey string

func TestContextPropagation(t *testing.T) {
	svc, stub := newSvc(t, []entity.Kind{"widget"}, true)
	want := "v-secret"
	key := ctxKey("token")
	ctx := context.WithValue(context.Background(), key, want)
	_, err := svc.Get(ctx, entity.GetOp{Ref: entity.Ref{Kind: "widget", ID: "1"}})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, _ := stub.lastContext().Value(key).(string)
	if got != want {
		t.Errorf("context value not propagated: got=%q want=%q", got, want)
	}
}

// ---------------------------------------------------------------------
// Compile-time check that the facade satisfies the Service interface.
// ---------------------------------------------------------------------

var _ Service = (*facade)(nil)
