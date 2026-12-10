package capability

import (
	"fmt"
	"sync"
	"testing"
)

// The historical characterization now requires source precedence in both orders.
func TestRegistryCharacterization_SourcePrecedence(t *testing.T) {
	local := Capability{
		Name: "example:inspect", Category: Processing, Trust: TrustLocal,
		DiscoverySource: "bundled", SourceRank: 1, Component: "tools", Source: "bundled-provider", Label: "Local inspection",
	}
	installed := Capability{
		Name: "example:inspect", Category: Storage, Trust: TrustCloud,
		DiscoverySource: "installed", SourceRank: 3, Component: "storage", Source: "installed-provider", Label: "Remote inspection",
	}
	for _, tc := range []struct {
		name        string
		order       []Capability
		sovereignty string
	}{
		{"bundled_then_installed", []Capability{local, installed}, "CLOUD"},
		{"installed_then_bundled", []Capability{installed, local}, "CLOUD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := New()
			if err := reg.ReplaceNamespace("manifest", tc.order); err != nil {
				t.Fatal(err)
			}
			all := reg.All()
			want := installed
			if len(all) != 1 || all[0] != want {
				t.Fatalf("source precedence must supply all metadata: got=%+v want=%+v", all, want)
			}
			if !reg.Has(want.Name) || reg.Sovereignty() != tc.sovereignty {
				t.Fatalf("source precedence must determine presence/sovereignty: has=%v sovereignty=%s", reg.Has(want.Name), reg.Sovereignty())
			}
		})
	}
}

func TestRegistrySnapshotRemovalTiesAndListeners(t *testing.T) {
	reg := New()
	low := Capability{Name: "opaque", Source: "z", Component: "b", SourceRank: 1, Trust: TrustLocal}
	high := Capability{Name: "opaque", Source: "a", Component: "a", SourceRank: 3, Trust: TrustCloud, Label: "winner"}
	other := high
	other.Source = "b"
	other.Label = "loser"
	for _, order := range [][]Capability{{low, high, other}, {other, high, low}, {high, low, other}} {
		if err := reg.ReplaceNamespace("manifest", order); err != nil {
			t.Fatal(err)
		}
		if got := reg.All(); len(got) != 1 || got[0] != high {
			t.Fatalf("deterministic winner metadata: %+v", got)
		}
	}
	calls := 0
	off := reg.OnChange(func() { calls++; _ = reg.All(); _ = reg.Sovereignty() })
	defer off()
	reg.Register(Capability{Name: "host", Source: "host"})
	if err := reg.ReplaceNamespace("manifest", []Capability{low}); err != nil {
		t.Fatal(err)
	}
	if reg.Sovereignty() != "LOCAL" || !reg.Has("host") {
		t.Fatal("removed winner or host contribution lost")
	}
	bad := low
	bad.Label = "conflict"
	if err := reg.ReplaceNamespace("manifest", []Capability{low, bad}); err == nil {
		t.Fatal("conflicting declaration admitted")
	}
	if calls != 2 {
		t.Fatalf("callback count %d", calls)
	}
	if err := reg.ReplaceNamespace("manifest", nil); err != nil {
		t.Fatal(err)
	}
	if reg.Has("opaque") || !reg.Has("host") {
		t.Fatal("stale snapshot")
	}
}
func TestRegistryConcurrentSnapshots(t *testing.T) {
	reg := New()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_ = reg.ReplaceNamespace("manifest", []Capability{{Name: "opaque", Source: "provider", SourceRank: 3}})
				_ = reg.All()
				_ = reg.Sovereignty()
			}
		}()
	}
	wg.Wait()
}

func TestRegistryEverySourceRankAndComponentTie(t *testing.T) {
	for _, ranks := range [][]int{{0, 1, 2, 3, 4}, {4, 3, 2, 1, 0}, {2, 4, 0, 3, 1}} {
		reg := New()
		var caps []Capability
		for _, rank := range ranks {
			caps = append(caps, Capability{Name: "opaque", Source: fmt.Sprint(rank), SourceRank: rank})
		}
		if err := reg.ReplaceNamespace("manifest", caps); err != nil {
			t.Fatal(err)
		}
		if got := reg.All()[0]; got.SourceRank != 4 {
			t.Fatalf("source ladder winner: %+v", got)
		}
	}
	a := Capability{Name: "opaque", Source: "same", Component: "a", SourceRank: 3, Label: "a"}
	b := a
	b.Component = "b"
	b.Label = "b"
	for _, order := range [][]Capability{{a, b}, {b, a}} {
		reg := New()
		if err := reg.ReplaceNamespace("manifest", order); err != nil {
			t.Fatal(err)
		}
		if reg.All()[0] != a {
			t.Fatalf("component tie is unstable: %+v", reg.All())
		}
	}
}

// Direct registrations retain the startup-to-open replacement behavior.
func TestRegistryDirectStorageRegistrationReplaces(t *testing.T) {
	reg := New()
	core := Capability{Name: "storage:local", Category: Storage, Trust: TrustLocal, Source: "core", Label: "Data stored in local SQLite database"}
	local := core
	local.Source = "weft-local"
	reg.Register(core)
	reg.Register(local)
	if got := reg.All(); len(got) != 1 || got[0] != local {
		t.Fatalf("direct storage registration must replace core with weft-local: got=%+v want=%+v", got, local)
	}
	if got := reg.Contributions(); len(got) != 1 || got[0] != local {
		t.Fatalf("superseded direct contributor retained: %+v", got)
	}
}

func TestRegistryDirectAndManifestInteraction(t *testing.T) {
	direct := Capability{Name: "opaque", Source: "host", Trust: TrustLocal}
	newer := direct
	newer.Source = "replacement"
	manifest := Capability{Name: "opaque", Source: "provider", Component: "tools", SourceRank: 1, DiscoverySource: "bundled", Trust: TrustCloud, Label: "Ranked metadata"}
	for _, manifestFirst := range []bool{true, false} {
		reg := New()
		publish := func() {
			t.Helper()
			if err := reg.ReplaceNamespace("manifest", []Capability{manifest}); err != nil {
				t.Fatal(err)
			}
		}
		if manifestFirst {
			publish()
		}
		reg.Register(direct)
		reg.Register(newer)
		if !manifestFirst {
			publish()
		}
		if got := reg.All(); len(got) != 1 || got[0] != manifest || reg.Sovereignty() != "CLOUD" {
			t.Fatalf("ranked manifest must supersede rank-zero direct registration: %+v", got)
		}
		if err := reg.ReplaceNamespace("manifest", nil); err != nil {
			t.Fatal(err)
		}
		if got := reg.All(); len(got) != 1 || got[0] != newer || reg.Sovereignty() != "LOCAL" {
			t.Fatalf("manifest removal must reveal latest direct registration: %+v", got)
		}
	}
}

func TestRegistryZeroValue(t *testing.T) {
	for _, manifestFirst := range []bool{true, false} {
		var reg Registry
		direct := Capability{Name: "opaque", Source: "host"}
		manifest := Capability{Name: "opaque", Source: "provider", SourceRank: 1, Trust: TrustCloud}
		publish := func() {
			t.Helper()
			if err := reg.ReplaceNamespace("manifest", []Capability{manifest}); err != nil {
				t.Fatal(err)
			}
		}
		if manifestFirst {
			publish()
		}
		reg.Register(direct)
		if !manifestFirst {
			publish()
		}
		if got := reg.All(); len(got) != 1 || got[0] != manifest || reg.Sovereignty() != "CLOUD" {
			t.Fatalf("zero-value registry resolution: %+v", got)
		}
		if err := reg.ReplaceNamespace("manifest", nil); err != nil {
			t.Fatal(err)
		}
		if got := reg.All(); len(got) != 1 || got[0] != direct {
			t.Fatalf("zero-value registry fallback: %+v", got)
		}
	}
}
