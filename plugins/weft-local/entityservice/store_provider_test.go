package entityservice

import (
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/entity"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestNewProviderFromStore_AllStoreBackedKinds locks the dropped-kind
// regression class: NewProviderFromStore must register an adapter for every
// kind the SQLite store can back. A missing Services field (e.g. Decisions,
// which the store implements and new.go wires, but which was silently omitted
// from the store-backed composition path) makes the corresponding kind return
// "unknown kind" instead of operating — a correctness bug invisible to the
// in-process newTestProvider helper, which only wires the core SDLC kinds.
func TestNewProviderFromStore_AllStoreBackedKinds(t *testing.T) {
	tmp := t.TempDir()
	store, err := pluginsqlite.New(filepath.Join(tmp, "test.db"), tmp, false)
	if err != nil {
		t.Fatalf("creating test store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	provider := NewProviderFromStore(store)

	got := make(map[entity.Kind]struct{}, len(provider.Kinds()))
	for _, k := range provider.Kinds() {
		got[k] = struct{}{}
	}

	want := []entity.Kind{
		KindProject,
		KindEpic,
		KindJourney,
		KindRelease,
		KindTask,
		KindDesign,
		KindReviewResult,
		KindDecision,
		KindTaskDependency,
		KindReleaseDependency,
		KindStatusLog,
	}
	for _, k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("NewProviderFromStore: missing adapter for store-backed kind %q", k)
		}
	}
	if len(provider.Kinds()) != len(want) {
		t.Errorf("NewProviderFromStore: kind count = %d, want %d (kinds=%v)",
			len(provider.Kinds()), len(want), provider.Kinds())
	}
}
