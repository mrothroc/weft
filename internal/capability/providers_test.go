package capability

import (
	"errors"
	"slices"
	"testing"
)

func TestRegistryProvidersTwoOrders(t *testing.T) {
	checkProviderOrders(t, []string{"ab", "ba"})
}
func TestRegistryProvidersThreePermutations(t *testing.T) {
	checkProviderOrders(t, []string{"abc", "acb", "bac", "bca", "cab", "cba"})
}
func checkProviderOrders(t *testing.T, orders []string) {
	t.Helper()
	rows := []Capability{
		{Name: "x", Source: "z", SourceRank: 4, Component: "c", Composable: true},
		{Name: "x", Source: "a", SourceRank: 3, Component: "a", Composable: true, Trust: TrustCloud, Label: "remote"},
		{Name: "x", Source: "a", SourceRank: 3, Component: "b", Composable: true},
	}
	for _, order := range orders {
		t.Run(order, func(t *testing.T) {
			r := New()
			var input []Capability
			for _, letter := range order {
				input = append(input, rows[letter-'a'])
			}
			if err := r.ReplaceNamespace("manifest", input); err != nil {
				t.Fatal(err)
			}
			got := r.Providers("x")
			want := rows[:len(order)]
			if !slices.Equal(got, want) || !slices.Equal(r.All(), rows[:1]) {
				t.Fatalf("providers %+v primary %+v, want %+v", got, r.All(), want)
			}
			got[0].Source = "mutated"
			got[1].Trust = TrustLocal
			if !slices.Equal(r.Providers("x"), want) || r.Sovereignty() != "CLOUD" {
				t.Fatal("secondary trust lost or registry storage escaped")
			}
		})
	}
}

func TestRegistryComposableConflictIsAtomic(t *testing.T) {
	r := New()
	a := Capability{Name: "x", Source: "a", SourceRank: 3, Component: "one", Composable: true}
	if err := r.ReplaceNamespace("a", []Capability{a}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	r.OnChange(func() { calls++; r.Providers("x") })
	mixed := Capability{Name: "x", Source: "b", SourceRank: 4, Component: "two"}
	divergent := a
	divergent.Label = "changed"
	for _, bad := range [][]Capability{{mixed}, {a, mixed}, {divergent}, {a, divergent}} {
		var conflict *ConflictError
		if err := r.ReplaceNamespace("b", bad); !errors.As(err, &conflict) {
			t.Errorf("expected conflict for %+v, got %v", bad, err)
		}
		if calls != 0 || !slices.Equal(r.Contributions(), []Capability{a}) {
			t.Fatal("failed replacement changed state or notified listeners")
		}
	}
}

func TestRegistryProviderLifecycle(t *testing.T) {
	r := New()
	direct := Capability{Name: "x", Source: "local", Composable: true}
	r.Register(direct)
	a := Capability{Name: "x", Source: "a", SourceRank: 3, Component: "one", Composable: true}
	b := Capability{Name: "x", Source: "b", SourceRank: 1, Component: "two", Composable: true, Trust: TrustCloud}
	var seen []Capability
	r.OnChange(func() { seen = r.Providers("x") })
	for _, tc := range []struct{ input, want []Capability }{
		{[]Capability{a, b, a}, []Capability{a, b}}, {[]Capability{a}, []Capability{a}}, {nil, []Capability{direct}},
	} {
		if err := r.ReplaceNamespace("manifest", tc.input); err != nil || !slices.Equal(seen, tc.want) {
			t.Fatalf("observed %v, want %v (%v)", seen, tc.want, err)
		}
	}
	r.Unregister("x")
	if r.Has("x") || r.Providers("x") != nil || seen != nil {
		t.Fatal("stale provider")
	}
}
