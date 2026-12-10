package plugin

import (
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
)

func TestParseManifest_EntitiesComponent(t *testing.T) {
	data := []byte(`name: test-plugin
version: 1.0.0
transport: stdio
binary: test-plugin
components:
  entities:
    enabled: true
    config:
      kinds:
        - kind: alpha
          capabilities:
            create: true
            list: true
            update: true
            action: true
            lifecycle: true
            validate: true
        - kind: beta
          capabilities:
            create: true
            list: true
`)

	manifest, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	entities := manifest.Components.Get("entities")
	if entities == nil || !entities.Enabled {
		t.Fatalf("entities component not parsed: %#v", entities)
	}

	parts := manifest.EnabledComponents()
	found := false
	for _, p := range parts {
		if p == "entities" {
			found = true
		}
	}
	if !found {
		t.Errorf("EnabledComponents() missing entities: %v", parts)
	}

	decls, err := manifest.DeclaredEntityKinds()
	if err != nil {
		t.Fatalf("DeclaredEntityKinds: %v", err)
	}
	if len(decls) != 2 {
		t.Fatalf("kinds len=%d want 2: %#v", len(decls), decls)
	}
	if decls[0].Kind != entity.Kind("alpha") {
		t.Errorf("kinds[0]=%q want alpha", decls[0].Kind)
	}
	if !decls[0].Capabilities.Lifecycle {
		t.Errorf("kinds[0] should have Lifecycle=true")
	}
	if !decls[0].Capabilities.Action {
		t.Errorf("kinds[0] should have Action=true")
	}
	if !decls[0].Capabilities.Validate {
		t.Errorf("kinds[0] should have Validate=true")
	}
	if decls[1].Kind != entity.Kind("beta") {
		t.Errorf("kinds[1]=%q want beta", decls[1].Kind)
	}
	if decls[1].Capabilities.Lifecycle {
		t.Errorf("kinds[1] should have Lifecycle=false")
	}
}

func TestDeclaredEntityKinds_NoComponent(t *testing.T) {
	m := &Manifest{}
	decls, err := m.DeclaredEntityKinds()
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if decls != nil {
		t.Errorf("decls=%v want nil", decls)
	}
}

func TestDeclaredEntityKinds_MalformedKinds(t *testing.T) {
	cases := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "kinds not a list",
			yaml: "name: t\nversion: 1.0.0\ntransport: stdio\nbinary: b\ncomponents:\n  entities:\n    enabled: true\n    config:\n      kinds: not-a-list\n",
			want: "must be a list",
		},
		{
			name: "entry missing kind",
			yaml: "name: t\nversion: 1.0.0\ntransport: stdio\nbinary: b\ncomponents:\n  entities:\n    enabled: true\n    config:\n      kinds:\n        - capabilities:\n            create: true\n",
			want: "kind is required",
		},
		{
			name: "kind empty string",
			yaml: "name: t\nversion: 1.0.0\ntransport: stdio\nbinary: b\ncomponents:\n  entities:\n    enabled: true\n    config:\n      kinds:\n        - kind: \"\"\n",
			want: "non-empty string",
		},
		{
			name: "capability non-bool value",
			yaml: "name: t\nversion: 1.0.0\ntransport: stdio\nbinary: b\ncomponents:\n  entities:\n    enabled: true\n    config:\n      kinds:\n        - kind: alpha\n          capabilities:\n            create: yes-please\n",
			want: "must be a bool",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, err := ParseManifest([]byte(tc.yaml))
			if err != nil {
				t.Fatalf("ParseManifest: %v", err)
			}
			_, err = m.DeclaredEntityKinds()
			if err == nil {
				t.Fatalf("expected error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err=%v want contains %q", err, tc.want)
			}
		})
	}
}

func TestParseCapabilities_AllEntityCapabilityFlags(t *testing.T) {
	input := map[string]any{}
	typ := reflect.TypeOf(entity.Capabilities{})
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if field.Type.Kind() != reflect.Bool {
			t.Fatalf("Capabilities.%s is %s, want bool", field.Name, field.Type)
		}
		key := strings.Split(field.Tag.Get("json"), ",")[0]
		if key == "" || key == "-" {
			t.Fatalf("Capabilities.%s missing json tag", field.Name)
		}
		input[key] = true
	}

	got, err := parseCapabilities(input)
	if err != nil {
		t.Fatalf("parseCapabilities: %v", err)
	}
	val := reflect.ValueOf(got)
	for i := 0; i < typ.NumField(); i++ {
		if !val.Field(i).Bool() {
			t.Fatalf("Capabilities.%s parsed false; update parseCapabilities for new field", typ.Field(i).Name)
		}
	}
}
