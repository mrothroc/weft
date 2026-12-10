package entitytest_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/testutil/entitytest"
)

var fullCaps = entity.Capabilities{
	Create:      true,
	Get:         true,
	List:        true,
	Update:      true,
	Delete:      true,
	BatchUpdate: true,
	Lifecycle:   true,
	History:     true,
}

func newFullProvider(t *testing.T) *entitytest.Provider {
	t.Helper()
	return entitytest.New(entitytest.Config{
		Kinds:        []entity.Kind{"alpha", "beta"},
		Capabilities: fullCaps,
	})
}

func TestProvider_ImplementsEntityProvider(t *testing.T) {
	var _ entity.Provider = entitytest.New(entitytest.Config{})
}

func TestKinds_ReturnsConfiguredKindsCopy(t *testing.T) {
	p := newFullProvider(t)
	kinds := p.Kinds()
	if len(kinds) != 2 || kinds[0] != "alpha" || kinds[1] != "beta" {
		t.Fatalf("Kinds() = %v, want [alpha beta]", kinds)
	}
	kinds[0] = "mutated"
	if got := p.Kinds(); got[0] != "alpha" {
		t.Error("Kinds() returned a shared slice; mutation leaked into the provider")
	}
}

func TestCapabilities_DefaultAndPerKindOverride(t *testing.T) {
	p := entitytest.New(entitytest.Config{
		Kinds:        []entity.Kind{"alpha", "beta"},
		Capabilities: entity.Capabilities{Get: true},
		CapabilitiesByKind: map[entity.Kind]entity.Capabilities{
			"beta": {List: true},
		},
	})
	if !p.Capabilities("alpha").Get {
		t.Error("alpha should inherit the default Capabilities{Get:true}")
	}
	if caps := p.Capabilities("beta"); !caps.List || caps.Get {
		t.Errorf("beta override = %+v, want {List:true} only", caps)
	}
	if got := p.Capabilities("unknown"); got != (entity.Capabilities{}) {
		t.Errorf("unknown kind Capabilities = %+v, want zero value", got)
	}
}

func TestGet_SeededRecordRoundTrips(t *testing.T) {
	p := newFullProvider(t)
	ref := entity.Ref{Kind: "alpha", ID: "a-1"}
	p.Seed(ref, entity.Record{Data: map[string]any{"label": "one"}})

	rec, err := p.Get(context.Background(), entity.GetOp{Ref: ref})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if rec.Ref != ref {
		t.Errorf("Ref = %+v, want %+v", rec.Ref, ref)
	}
	if rec.Data["label"] != "one" {
		t.Errorf("Data[label] = %v, want one", rec.Data["label"])
	}
}

func TestGet_MissingRecordReturnsNotFound(t *testing.T) {
	p := newFullProvider(t)
	_, err := p.Get(context.Background(), entity.GetOp{Ref: entity.Ref{Kind: "alpha", ID: "nope"}})
	if !errors.Is(err, entity.ErrNotFound) {
		t.Fatalf("Get(missing) err = %v, want ErrNotFound", err)
	}
}

func TestOps_UnknownKindReturnsInvalid(t *testing.T) {
	p := newFullProvider(t)
	_, err := p.Get(context.Background(), entity.GetOp{Ref: entity.Ref{Kind: "gamma", ID: "g-1"}})
	if !errors.Is(err, entity.ErrInvalid) {
		t.Fatalf("Get(unknown kind) err = %v, want ErrInvalid", err)
	}
}

func TestOps_DisabledCapabilityReturnsServiceUnavailable(t *testing.T) {
	p := entitytest.New(entitytest.Config{
		Kinds:        []entity.Kind{"alpha"},
		Capabilities: entity.Capabilities{Get: true},
	})
	ctx := context.Background()
	if _, err := p.Create(ctx, entity.CreateOp{Kind: "alpha", Data: map[string]any{}}); !errors.Is(err, entity.ErrServiceUnavailable) {
		t.Errorf("Create err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := p.List(ctx, entity.ListOp{Kind: "alpha"}); !errors.Is(err, entity.ErrServiceUnavailable) {
		t.Errorf("List err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := p.Update(ctx, entity.UpdateOp{Ref: entity.Ref{Kind: "alpha", ID: "x"}}); !errors.Is(err, entity.ErrServiceUnavailable) {
		t.Errorf("Update err = %v, want ErrServiceUnavailable", err)
	}
	if err := p.Delete(ctx, entity.DeleteOp{Ref: entity.Ref{Kind: "alpha", ID: "x"}}); !errors.Is(err, entity.ErrServiceUnavailable) {
		t.Errorf("Delete err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := p.BatchUpdate(ctx, entity.BatchUpdateOp{Kind: "alpha"}); !errors.Is(err, entity.ErrServiceUnavailable) {
		t.Errorf("BatchUpdate err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: entity.Ref{Kind: "alpha", ID: "x"}, Stage: "s"}); !errors.Is(err, entity.ErrServiceUnavailable) {
		t.Errorf("Transition err = %v, want ErrServiceUnavailable", err)
	}
	if _, err := p.History(ctx, entity.Ref{Kind: "alpha", ID: "x"}); !errors.Is(err, entity.ErrServiceUnavailable) {
		t.Errorf("History err = %v, want ErrServiceUnavailable", err)
	}
}

func TestCreate_StoresRecordAndAssignsID(t *testing.T) {
	p := newFullProvider(t)
	ctx := context.Background()

	rec, err := p.Create(ctx, entity.CreateOp{Kind: "alpha", Data: map[string]any{"id": "a-1", "label": "one"}})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if rec.Ref != (entity.Ref{Kind: "alpha", ID: "a-1"}) {
		t.Errorf("Ref = %+v, want alpha/a-1", rec.Ref)
	}
	if rec.Version == "" {
		t.Error("Create returned empty Version")
	}

	// Duplicate ID conflicts.
	if _, err := p.Create(ctx, entity.CreateOp{Kind: "alpha", Data: map[string]any{"id": "a-1"}}); !errors.Is(err, entity.ErrConflict) {
		t.Errorf("Create(duplicate) err = %v, want ErrConflict", err)
	}

	// No id key: provider assigns one.
	gen, err := p.Create(ctx, entity.CreateOp{Kind: "alpha", Data: map[string]any{"label": "two"}})
	if err != nil {
		t.Fatalf("Create(generated id): %v", err)
	}
	if gen.Ref.ID == "" {
		t.Error("Create did not assign an ID")
	}
}

func TestList_FiltersAndLimits(t *testing.T) {
	p := newFullProvider(t)
	p.Seed(entity.Ref{Kind: "alpha", ID: "a-1"}, entity.Record{Data: map[string]any{"color": "green"}})
	p.Seed(entity.Ref{Kind: "alpha", ID: "a-2"}, entity.Record{Data: map[string]any{"color": "blue"}})
	p.Seed(entity.Ref{Kind: "beta", ID: "b-1"}, entity.Record{Data: map[string]any{"color": "green"}})
	ctx := context.Background()

	all, err := p.List(ctx, entity.ListOp{Kind: "alpha"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("List(alpha) = %d records, want 2", len(all))
	}

	greens, err := p.List(ctx, entity.ListOp{
		Kind:   "alpha",
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{{Field: "color", Op: entity.OpEqual, Value: "green"}}},
	})
	if err != nil {
		t.Fatalf("List(filtered): %v", err)
	}
	if len(greens) != 1 || greens[0].Ref.ID != "a-1" {
		t.Fatalf("List(color=green) = %+v, want [a-1]", greens)
	}

	limited, err := p.List(ctx, entity.ListOp{Kind: "alpha", Page: entity.Page{Limit: 1}})
	if err != nil {
		t.Fatalf("List(limit): %v", err)
	}
	if len(limited) != 1 {
		t.Fatalf("List(limit=1) = %d records, want 1", len(limited))
	}

	if _, err := p.List(ctx, entity.ListOp{Kind: "alpha", Page: entity.Page{Cursor: "tok"}}); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("List(cursor) err = %v, want ErrInvalid (unsupported by fake)", err)
	}
}

func TestUpdate_MergesDataAndEnforcesOCC(t *testing.T) {
	p := newFullProvider(t)
	ref := entity.Ref{Kind: "alpha", ID: "a-1"}
	p.Seed(ref, entity.Record{Data: map[string]any{"label": "one", "color": "green"}, Version: "1"})
	ctx := context.Background()

	rec, err := p.Update(ctx, entity.UpdateOp{Ref: ref, Data: map[string]any{"label": "two"}})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if rec.Data["label"] != "two" || rec.Data["color"] != "green" {
		t.Errorf("Update merged Data = %+v, want label=two color=green", rec.Data)
	}
	if rec.Version == "1" {
		t.Error("Update did not bump Version")
	}

	if _, err := p.Update(ctx, entity.UpdateOp{Ref: ref, Data: map[string]any{}, IfMatchVersion: "stale"}); !errors.Is(err, entity.ErrConflict) {
		t.Errorf("Update(stale OCC) err = %v, want ErrConflict", err)
	}
	if _, err := p.Update(ctx, entity.UpdateOp{Ref: entity.Ref{Kind: "alpha", ID: "missing"}}); !errors.Is(err, entity.ErrNotFound) {
		t.Errorf("Update(missing) err = %v, want ErrNotFound", err)
	}
}

func TestDelete_RemovesRecord(t *testing.T) {
	p := newFullProvider(t)
	ref := entity.Ref{Kind: "alpha", ID: "a-1"}
	p.Seed(ref, entity.Record{})
	ctx := context.Background()

	if err := p.Delete(ctx, entity.DeleteOp{Ref: ref}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := p.Get(ctx, entity.GetOp{Ref: ref}); !errors.Is(err, entity.ErrNotFound) {
		t.Errorf("Get after Delete err = %v, want ErrNotFound", err)
	}
	if err := p.Delete(ctx, entity.DeleteOp{Ref: ref}); !errors.Is(err, entity.ErrNotFound) {
		t.Errorf("Delete(missing) err = %v, want ErrNotFound", err)
	}
}

func TestBatchUpdate_RejectsEmptyFilterAndCountsMatches(t *testing.T) {
	p := newFullProvider(t)
	p.Seed(entity.Ref{Kind: "alpha", ID: "a-1"}, entity.Record{Data: map[string]any{"color": "green"}})
	p.Seed(entity.Ref{Kind: "alpha", ID: "a-2"}, entity.Record{Data: map[string]any{"color": "green"}})
	p.Seed(entity.Ref{Kind: "alpha", ID: "a-3"}, entity.Record{Data: map[string]any{"color": "blue"}})
	ctx := context.Background()

	if _, err := p.BatchUpdate(ctx, entity.BatchUpdateOp{Kind: "alpha"}); !errors.Is(err, entity.ErrInvalid) {
		t.Fatalf("BatchUpdate(empty filter) err = %v, want ErrInvalid", err)
	}

	n, err := p.BatchUpdate(ctx, entity.BatchUpdateOp{
		Kind:   "alpha",
		Filter: entity.Filter{Predicates: []entity.FieldPredicate{{Field: "color", Op: entity.OpEqual, Value: "green"}}},
		Data:   map[string]any{"color": "teal"},
	})
	if err != nil {
		t.Fatalf("BatchUpdate: %v", err)
	}
	if n != 2 {
		t.Fatalf("BatchUpdate count = %d, want 2", n)
	}
	rec, err := p.Get(ctx, entity.GetOp{Ref: entity.Ref{Kind: "alpha", ID: "a-1"}})
	if err != nil {
		t.Fatalf("Get after BatchUpdate: %v", err)
	}
	if rec.Data["color"] != "teal" {
		t.Errorf("Data[color] = %v, want teal", rec.Data["color"])
	}
}

func TestTransitionAndHistory_RecordAuditTrail(t *testing.T) {
	p := newFullProvider(t)
	ref := entity.Ref{Kind: "alpha", ID: "a-1"}
	p.Seed(ref, entity.Record{Lifecycle: "start"})
	ctx := context.Background()

	rec, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "middle", ActorID: "tester"})
	if err != nil {
		t.Fatalf("Transition: %v", err)
	}
	if rec.Lifecycle != "middle" {
		t.Errorf("Lifecycle = %q, want middle", rec.Lifecycle)
	}

	if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref, Stage: "middle"}); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("Transition(same stage) err = %v, want ErrInvalid", err)
	}
	if _, err := p.Transition(ctx, entity.LifecycleOp{Ref: ref}); !errors.Is(err, entity.ErrInvalid) {
		t.Errorf("Transition(zero stage) err = %v, want ErrInvalid", err)
	}

	history, err := p.History(ctx, ref)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if len(history) != 1 {
		t.Fatalf("History = %d transitions, want 1", len(history))
	}
	tr := history[0]
	if tr.FromStage != "start" || tr.ToStage != "middle" || tr.ActorID != "tester" {
		t.Errorf("Transition record = %+v, want start->middle by tester", tr)
	}
	if tr.At.IsZero() || tr.At.After(time.Now().Add(time.Minute)) {
		t.Errorf("Transition.At = %v, want recent timestamp", tr.At)
	}
}

func TestConfigRecords_PreSeed(t *testing.T) {
	ref := entity.Ref{Kind: "alpha", ID: "a-1"}
	p := entitytest.New(entitytest.Config{
		Kinds:        []entity.Kind{"alpha"},
		Capabilities: entity.Capabilities{Get: true},
		Records:      []entity.Record{{Ref: ref, Data: map[string]any{"label": "preseed"}}},
	})
	rec, err := p.Get(context.Background(), entity.GetOp{Ref: ref})
	if err != nil {
		t.Fatalf("Get(pre-seeded): %v", err)
	}
	if rec.Data["label"] != "preseed" {
		t.Errorf("Data[label] = %v, want preseed", rec.Data["label"])
	}
}

func TestNew_PermissiveForRegistryNegativeCases(t *testing.T) {
	// The registry, not the fake, owns kind validation. New must accept
	// nil, empty, and duplicate kinds so registry rejection tests can
	// construct intentionally-bad providers.
	for _, kinds := range [][]entity.Kind{nil, {""}, {"x", "x"}} {
		p := entitytest.New(entitytest.Config{Kinds: kinds})
		if got := len(p.Kinds()); got != len(kinds) {
			t.Errorf("Kinds() len = %d, want %d for %v", got, len(kinds), kinds)
		}
	}
}
