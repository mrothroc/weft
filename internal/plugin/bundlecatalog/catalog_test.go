package bundlecatalog

import (
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestSectionsCoverEveryBundleManifestField(t *testing.T) {
	typeOfBundle := reflect.TypeOf(plugin.Bundle{})
	want := make(map[string]bool, typeOfBundle.NumField())
	for i := 0; i < typeOfBundle.NumField(); i++ {
		name := strings.Split(typeOfBundle.Field(i).Tag.Get("yaml"), ",")[0]
		want[name] = true
	}

	got := make(map[string]bool, len(Sections))
	for _, section := range Sections {
		if got[section.Name] {
			t.Fatalf("duplicate catalog section %q", section.Name)
		}
		got[section.Name] = true
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("catalog sections = %v, want Bundle YAML fields %v", got, want)
	}
}

func TestSectionsUseKnownStatus(t *testing.T) {
	for _, section := range Sections {
		if section.Status != Active && section.Status != InventoryOnly {
			t.Errorf("section %q status = %q", section.Name, section.Status)
		}
	}
}
