package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestComponentMapAccessors(t *testing.T) {
	var cm ComponentMap
	if got := cm.Get("gates"); got != nil {
		t.Fatalf("zero Get = %#v, want nil", got)
	}
	if got := cm.Names(); len(got) != 0 {
		t.Fatalf("zero Names = %v, want empty", got)
	}
	if got := cm.EnabledNames(); len(got) != 0 {
		t.Fatalf("zero EnabledNames = %v, want empty", got)
	}
	if cm.HasAny() {
		t.Fatal("zero HasAny = true, want false")
	}
	if cm.Len() != 0 {
		t.Fatalf("zero Len = %d, want 0", cm.Len())
	}
	if got := cm.AllComponents(); len(got) != 0 {
		t.Fatalf("zero AllComponents = %v, want empty", got)
	}
	if got := cm.AllNamedComponents(); len(got) != 0 {
		t.Fatalf("zero AllNamedComponents = %v, want empty", got)
	}

	cm.Set("", &Component{Enabled: true})
	if cm.HasAny() {
		t.Fatal("Set with empty name should be ignored")
	}

	disabled := &Component{Enabled: false}
	enabled := &Component{Enabled: true}
	replacement := &Component{Enabled: true, Config: map[string]interface{}{"kind": "replacement"}}

	cm.Set("gates", disabled)
	cm.Set("storage", enabled)
	cm.Set("gates", replacement)

	if got := cm.Get("gates"); got != replacement {
		t.Fatalf("Get(gates) = %#v, want replacement", got)
	}
	if got, want := cm.Names(), []string{"gates", "storage"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	if got, want := cm.EnabledNames(), []string{"gates", "storage"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("EnabledNames = %v, want %v", got, want)
	}
	if !cm.HasAny() {
		t.Fatal("HasAny = false, want true for declared components")
	}
	if cm.Len() != 2 {
		t.Fatalf("Len = %d, want 2", cm.Len())
	}
	if got, want := cm.AllComponents(), []*Component{replacement, enabled}; !reflect.DeepEqual(got, want) {
		t.Fatalf("AllComponents = %#v, want %#v", got, want)
	}

	named := cm.AllNamedComponents()
	named["gates"] = disabled
	if got := cm.Get("gates"); got != replacement {
		t.Fatalf("AllNamedComponents returned live map; gates = %#v", got)
	}

	cm.Set("gates", nil)
	if got := cm.Get("gates"); got != nil {
		t.Fatalf("Get(gates) after delete = %#v, want nil", got)
	}
	if got, want := cm.Names(), []string{"storage"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Names after delete = %v, want %v", got, want)
	}
	if got, want := cm.EnabledNames(), []string{"storage"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("EnabledNames after delete = %v, want %v", got, want)
	}
}

func TestComponentMapHasAnyDeclaredButDisabled(t *testing.T) {
	cm := NewComponentMap(map[string]*Component{
		"gates": {Enabled: false},
	})
	if !cm.HasAny() {
		t.Fatal("HasAny = false, want true for declared disabled component")
	}
	if got := cm.EnabledNames(); len(got) != 0 {
		t.Fatalf("EnabledNames = %v, want empty", got)
	}
}

func TestNewComponentMapSortedDeterminism(t *testing.T) {
	storage := &Component{Enabled: true}
	auth := &Component{Enabled: true}
	bad := &Component{Enabled: false}
	cm := NewComponentMap(map[string]*Component{
		"storage": storage,
		"":        {Enabled: true},
		"auth":    auth,
		"Bad":     bad,
	})
	if got, want := cm.Names(), []string{"Bad", "auth", "storage"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	if cm.Get("Bad") != bad || cm.Get("auth") != auth || cm.Get("storage") != storage {
		t.Fatalf("NewComponentMap did not preserve component pointers")
	}
}

func TestComponentMapYAMLUnmarshalPreservesOrder(t *testing.T) {
	var cm ComponentMap
	data := []byte(`storage:
  enabled: true
gates:
  enabled: false
auth:
  enabled: true
`)
	if err := yaml.Unmarshal(data, &cm); err != nil {
		t.Fatalf("UnmarshalYAML: %v", err)
	}
	if got, want := cm.Names(), []string{"storage", "gates", "auth"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	if got, want := cm.EnabledNames(), []string{"storage", "auth"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("EnabledNames = %v, want %v", got, want)
	}
}

func TestComponentMapYAMLUnmarshalErrors(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{
			name: "duplicate key",
			data: "gates:\n  enabled: true\ngates:\n  enabled: false\n",
			want: "duplicate component",
		},
		{
			name: "uppercase key",
			data: "Gates:\n  enabled: true\n",
			want: "component name",
		},
		{
			name: "space in key",
			data: "x y:\n  enabled: true\n",
			want: "component name",
		},
		{
			name: "sequence",
			data: "- gates\n",
			want: "mapping",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cm ComponentMap
			err := yaml.Unmarshal([]byte(tt.data), &cm)
			if err == nil {
				t.Fatalf("expected error containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want contains %q", err, tt.want)
			}
		})
	}
}

func TestComponentMapYAMLNullAndAbsent(t *testing.T) {
	var cm ComponentMap
	if err := yaml.Unmarshal([]byte("null\n"), &cm); err != nil {
		t.Fatalf("Unmarshal null: %v", err)
	}
	if cm.HasAny() {
		t.Fatal("null ComponentMap HasAny = true, want false")
	}

	var m Manifest
	if err := yaml.Unmarshal([]byte("name: p\nversion: 1.0.0\ntransport: stdio\nbinary: b\n"), &m); err != nil {
		t.Fatalf("Unmarshal manifest without components: %v", err)
	}
	if m.Components.HasAny() {
		t.Fatal("absent components HasAny = true, want false")
	}
}

func TestComponentMapYAMLFullComponentDecode(t *testing.T) {
	var cm ComponentMap
	data := []byte(`gates:
  enabled: true
  activate_when:
    mode: [local, cloud]
  handles_gate_types: [design, code]
  capabilities:
    - name: evaluate
      category: review
      trust: high
      label: Evaluate
  config:
    retries: 2
`)
	if err := yaml.Unmarshal(data, &cm); err != nil {
		t.Fatalf("UnmarshalYAML: %v", err)
	}
	got := cm.Get("gates")
	if got == nil {
		t.Fatal("gates component missing")
	}
	want := &Component{
		Enabled:          true,
		ActivateWhen:     map[string]interface{}{"mode": []interface{}{"local", "cloud"}},
		HandlesGateTypes: []string{"design", "code"},
		Capabilities: []CapabilityDecl{{
			Name:     "evaluate",
			Category: "review",
			Trust:    "high",
			Label:    "Evaluate",
		}},
		Config: map[string]interface{}{"retries": 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("component = %#v, want %#v", got, want)
	}
}

func TestComponentMapYAMLMarshalPreservesOrderAndShape(t *testing.T) {
	var cm ComponentMap
	cm.Set("storage", &Component{Enabled: true})
	cm.Set("gates", &Component{Enabled: false, HandlesGateTypes: []string{"design"}})

	data, err := yaml.Marshal(cm)
	if err != nil {
		t.Fatalf("MarshalYAML: %v", err)
	}
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		t.Fatalf("marshal output is invalid YAML: %v\n%s", err, data)
	}
	mapping := node.Content[0]
	if mapping.Kind != yaml.MappingNode {
		t.Fatalf("marshal node kind = %v, want mapping", mapping.Kind)
	}
	if got, want := mapping.Content[0].Value, "storage"; got != want {
		t.Fatalf("first key = %q, want %q\n%s", got, want, data)
	}
	if got, want := mapping.Content[2].Value, "gates"; got != want {
		t.Fatalf("second key = %q, want %q\n%s", got, want, data)
	}
	if !strings.Contains(string(data), "handles_gate_types:") {
		t.Fatalf("marshal output missing handles_gate_types:\n%s", data)
	}
}

func TestComponentMapJSONOrderedObjectRoundTrip(t *testing.T) {
	input := []byte(`{"storage":{"enabled":true},"gates":{"enabled":false},"auth":{"enabled":true}}`)
	var cm ComponentMap
	if err := json.Unmarshal(input, &cm); err != nil {
		t.Fatalf("UnmarshalJSON: %v", err)
	}
	if got, want := cm.Names(), []string{"storage", "gates", "auth"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Names = %v, want %v", got, want)
	}
	out, err := json.Marshal(cm)
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	if string(out) != string(input) {
		t.Fatalf("MarshalJSON = %s, want %s", out, input)
	}
	var roundTrip ComponentMap
	if err := json.Unmarshal(out, &roundTrip); err != nil {
		t.Fatalf("round-trip UnmarshalJSON: %v", err)
	}
	if !reflect.DeepEqual(cm.Names(), roundTrip.Names()) {
		t.Fatalf("round-trip Names = %v, want %v", roundTrip.Names(), cm.Names())
	}
	for _, name := range cm.Names() {
		if !reflect.DeepEqual(cm.Get(name), roundTrip.Get(name)) {
			t.Fatalf("round-trip component %q = %#v, want %#v", name, roundTrip.Get(name), cm.Get(name))
		}
	}
}

func TestComponentMapJSONArrayRejected(t *testing.T) {
	var cm ComponentMap
	err := json.Unmarshal([]byte(`["gates","auth"]`), &cm)
	if err == nil {
		t.Fatal("expected UnmarshalJSON to reject the legacy array form, got nil error")
	}
	for _, want := range []string{"components", "object", "array", "no longer supported"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q missing substring %q", err.Error(), want)
		}
	}
}

func TestParseManifestArrayComponentsRejected(t *testing.T) {
	// The exact loader the registry install path (registry.go Install) uses.
	manifest := []byte(`{"name":"legacy","version":"1.0.0","transport":"stdio","binary":"legacy","components":["gates","auth"]}`)
	_, err := ParseManifest(manifest)
	if err == nil {
		t.Fatal("expected ParseManifest to reject array-form components, got nil error")
	}
	if !strings.Contains(err.Error(), "components") || !strings.Contains(err.Error(), "array") {
		t.Errorf("error %q should name components and mention the array form", err.Error())
	}
}

func TestComponentMapJSONEmptyAndNull(t *testing.T) {
	for _, input := range []string{`{}`, `null`} {
		t.Run(input, func(t *testing.T) {
			var cm ComponentMap
			if err := json.Unmarshal([]byte(input), &cm); err != nil {
				t.Fatalf("UnmarshalJSON(%s): %v", input, err)
			}
			if cm.HasAny() {
				t.Fatalf("UnmarshalJSON(%s) HasAny = true, want false", input)
			}
		})
	}
	out, err := json.Marshal(ComponentMap{})
	if err != nil {
		t.Fatalf("MarshalJSON empty: %v", err)
	}
	if string(out) != `{}` {
		t.Fatalf("MarshalJSON empty = %s, want {}", out)
	}
}

func TestComponentMapJSONErrors(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{
			name: "malformed type",
			data: `true`,
			want: "components must be a JSON object",
		},
		{
			name: "uppercase object key",
			data: `{"Gates":{}}`,
			want: "component name",
		},
		{
			name: "array bad name",
			data: `["gates","x y"]`,
			want: "component name",
		},
		{
			name: "duplicate object key",
			data: `{"gates":{},"gates":{"enabled":true}}`,
			want: "duplicate component",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cm ComponentMap
			err := json.Unmarshal([]byte(tt.data), &cm)
			if err == nil {
				t.Fatalf("expected error containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want contains %q", err, tt.want)
			}
		})
	}
}

func TestComponentMapGoldenRoundTripRealManifestComponents(t *testing.T) {
	fixtures := []string{
		"weft-local.plugin.yaml",
		"weft-platform.plugin.yaml",
		"weft-sdlc.plugin.yaml",
		"weft-example.plugin.yaml",
	}
	for _, fixture := range fixtures {
		t.Run(fixture, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", fixture))
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			wantEnabled := enabledComponentKeysFromYAML(t, data)
			components := componentMapFromManifestYAML(t, data)

			manifest := Manifest{Components: components}
			if got := manifest.EnabledComponents(); !reflect.DeepEqual(got, wantEnabled) {
				t.Fatalf("EnabledComponents = %v, want %v", got, wantEnabled)
			}

			encoded, err := yaml.Marshal(components)
			if err != nil {
				t.Fatalf("Marshal components: %v", err)
			}
			var roundTrip ComponentMap
			if err := yaml.Unmarshal(encoded, &roundTrip); err != nil {
				t.Fatalf("Unmarshal marshaled components: %v", err)
			}
			if got, want := roundTrip.Names(), components.Names(); !reflect.DeepEqual(got, want) {
				t.Fatalf("round-trip Names = %v, want %v\n%s", got, want, encoded)
			}
			for _, name := range components.Names() {
				if !reflect.DeepEqual(roundTrip.Get(name), components.Get(name)) {
					t.Fatalf("round-trip component %q = %#v, want %#v", name, roundTrip.Get(name), components.Get(name))
				}
			}
		})
	}
}

func enabledComponentKeysFromYAML(t *testing.T, data []byte) []string {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse fixture YAML: %v", err)
	}
	if len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "components" {
			continue
		}
		components := root.Content[i+1]
		if components.Kind != yaml.MappingNode {
			return nil
		}
		var out []string
		for j := 0; j+1 < len(components.Content); j += 2 {
			name := components.Content[j].Value
			component := components.Content[j+1]
			if component.Kind != yaml.MappingNode {
				continue
			}
			for k := 0; k+1 < len(component.Content); k += 2 {
				if component.Content[k].Value == "enabled" && component.Content[k+1].Value == "true" {
					out = append(out, name)
				}
			}
		}
		return out
	}
	return nil
}

func componentMapFromManifestYAML(t *testing.T, data []byte) ComponentMap {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse fixture YAML: %v", err)
	}
	if len(doc.Content) == 0 {
		return ComponentMap{}
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "components" {
			continue
		}
		var cm ComponentMap
		if err := root.Content[i+1].Decode(&cm); err != nil {
			t.Fatalf("decode fixture components: %v", err)
		}
		return cm
	}
	return ComponentMap{}
}
