package dispatch

import (
	"reflect"
	"testing"
)

func TestOfferedExecutorsPopulation(t *testing.T) {
	for _, explicit := range []string{"", "named-alias"} {
		t.Run(explicit, func(t *testing.T) {
			namedCalls, inventoryCalls := 0, 0
			named, inventory := []string{"named-alias", "automatic"}, []string{"automatic"}
			got := OfferedExecutors(explicit, func() []string { namedCalls++; return named }, func() []string { inventoryCalls++; return inventory })
			want := inventory
			if explicit != "" {
				want = named
			}
			if !reflect.DeepEqual(got, want) || namedCalls+inventoryCalls != 1 || (explicit == "" && namedCalls != 0) || (explicit != "" && inventoryCalls != 0) {
				t.Fatal("offered population or callback selection changed")
			}
			got[0] = "changed"
			if want[0] == "changed" {
				t.Fatal("offered names alias the inventory source")
			}
		})
	}
	if OfferedExecutors("named", nil, func() []string { t.Fatal("fell back to automatic inventory"); return nil }) != nil {
		t.Fatal("missing named source must remain nil")
	}
	if got := OfferedExecutors("", nil, func() []string { return []string{} }); got == nil || len(got) != 0 {
		t.Fatal("empty inventory must remain non-nil")
	}
}
