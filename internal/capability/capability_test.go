package capability

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestRegistry_RegisterAndHas(t *testing.T) {
	r := New()
	if r.Has("storage:cloud") {
		t.Fatal("empty registry should not have any capability")
	}
	r.Register(Capability{Name: "storage:cloud", Category: Storage, Trust: TrustCloud, Source: "example-cloud"})
	if !r.Has("storage:cloud") {
		t.Fatal("registry should have storage:cloud after Register")
	}
}

func TestRegistry_Unregister(t *testing.T) {
	r := New()
	r.Register(Capability{Name: "review:design", Category: Review, Trust: TrustCloud, Source: "example-cloud"})
	r.Unregister("review:design")
	if r.Has("review:design") {
		t.Fatal("capability should be gone after Unregister")
	}
}

func TestRegistry_UnregisterNonexistent(t *testing.T) {
	r := New()
	r.Unregister("does-not-exist") // should not panic
}

func TestRegistry_Sovereignty(t *testing.T) {
	r := New()
	// Empty registry → LOCAL
	if s := r.Sovereignty(); s != "LOCAL" {
		t.Fatalf("empty registry sovereignty = %q, want LOCAL", s)
	}
	// Local-only capability → still LOCAL
	r.Register(Capability{Name: "storage:local", Trust: TrustLocal, Source: "core"})
	if s := r.Sovereignty(); s != "LOCAL" {
		t.Fatalf("local-only sovereignty = %q, want LOCAL", s)
	}
	// Add cloud capability → CLOUD
	r.Register(Capability{Name: "review:code", Trust: TrustCloud, Source: "example-cloud"})
	if s := r.Sovereignty(); s != "CLOUD" {
		t.Fatalf("cloud capability sovereignty = %q, want CLOUD", s)
	}
	// Remove cloud capability → back to LOCAL
	r.Unregister("review:code")
	if s := r.Sovereignty(); s != "LOCAL" {
		t.Fatalf("after unregister sovereignty = %q, want LOCAL", s)
	}
}

func TestCapability_Label(t *testing.T) {
	r := New()
	r.Register(Capability{
		Name: "storage:cloud", Category: Storage, Trust: TrustCloud,
		Source: "example-cloud", Label: "Data stored in BigQuery",
	})
	caps := r.All()
	if len(caps) != 1 || caps[0].Label != "Data stored in BigQuery" {
		t.Fatalf("Label not preserved: %+v", caps)
	}
}

func TestRegistry_All(t *testing.T) {
	r := New()
	r.Register(Capability{Name: "a", Category: Storage, Trust: TrustLocal, Source: "core"})
	r.Register(Capability{Name: "b", Category: Review, Trust: TrustCloud, Source: "example-cloud"})
	all := r.All()
	if len(all) != 2 {
		t.Fatalf("expected 2 capabilities, got %d", len(all))
	}
	names := map[string]bool{}
	for _, c := range all {
		names[c.Name] = true
	}
	if !names["a"] || !names["b"] {
		t.Fatalf("unexpected capabilities: %v", all)
	}
}

func TestRegistry_ReplaceOnDuplicate(t *testing.T) {
	r := New()
	r.Register(Capability{Name: "x", Category: Storage, Trust: TrustLocal, Source: "old"})
	r.Register(Capability{Name: "x", Category: Storage, Trust: TrustCloud, Source: "new"})
	all := r.All()
	if len(all) != 1 {
		t.Fatalf("expected 1 capability after replacement, got %d", len(all))
	}
	if all[0].Source != "new" {
		t.Fatalf("expected source 'new', got %q", all[0].Source)
	}
}

func TestRegistry_OnChange(t *testing.T) {
	r := New()
	var count atomic.Int32
	unsub := r.OnChange(func() { count.Add(1) })

	r.Register(Capability{Name: "a", Category: Storage, Trust: TrustLocal, Source: "core"})
	if count.Load() != 1 {
		t.Fatalf("expected 1 notification after Register, got %d", count.Load())
	}

	r.Unregister("a")
	if count.Load() != 2 {
		t.Fatalf("expected 2 notifications after Unregister, got %d", count.Load())
	}

	// Unregister non-existent should not fire.
	r.Unregister("does-not-exist")
	if count.Load() != 2 {
		t.Fatalf("expected still 2 after no-op Unregister, got %d", count.Load())
	}

	unsub()
	r.Register(Capability{Name: "b", Category: Auth, Trust: TrustCloud, Source: "example-cloud"})
	if count.Load() != 2 {
		t.Fatalf("expected still 2 after unsubscribe, got %d", count.Load())
	}
}

func TestRegistry_ConcurrentAccess(t *testing.T) {
	r := New()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := "cap-" + string(rune('A'+i%26))
			r.Register(Capability{Name: name, Category: Storage, Trust: TrustLocal, Source: "test"})
			r.Has(name)
			r.Sovereignty()
			r.All()
			r.Unregister(name)
		}(i)
	}
	wg.Wait()
}

func TestTrust_String(t *testing.T) {
	if TrustLocal.String() != "local" {
		t.Errorf("TrustLocal = %q", TrustLocal.String())
	}
	if TrustCloud.String() != "cloud" {
		t.Errorf("TrustCloud = %q", TrustCloud.String())
	}
}
