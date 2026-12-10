package process

import (
	"strings"
	"testing"
)

func TestSchemaValidationStatusProjection(t *testing.T) {
	for _, tc := range []struct {
		name, route, target, want string
	}{
		{name: "marked route", route: "route", target: "active"},
		{name: "unmarked unknown", route: "route", want: `process "opaque" declares unknown entity state(s): route (allowed: active, queued)`},
		{name: "unknown target", route: "route", target: "absent", want: "unknown status"},
		{name: "public route", route: "queued", target: "active", want: "both a route"},
		{name: "self target", route: "route", target: "route", want: "both a route"},
		{name: "route target", route: "route", target: "other_route", want: "targets route"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			def := &ProcessDefinition{Name: "opaque", States: map[string]State{
				"queued": {Name: "queued"}, "active": {Name: "active"},
			}}
			def.States[tc.route] = State{Name: tc.route, StatusProjection: tc.target}
			if tc.name == "route target" {
				def.States["other_route"] = State{Name: "other_route", StatusProjection: "active"}
			}
			for _, strict := range []bool{false, true} {
				err := VerifyStates(def, []string{"queued", "active"}, "entity")
				if strict {
					err = ValidateAgainstSchema(def, []string{"queued", "active"}, "entity", SchemaValidationOptions{})
				}
				if tc.want == "" {
					if err != nil {
						t.Fatalf("marked route rejected (strict=%v): %v", strict, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("strict=%v: got %v, want %q", strict, err, tc.want)
				}
			}
		})
	}
}
