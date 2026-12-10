package weftlocal

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/paramcontract"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

func TestDecisionAlternatives(t *testing.T) {
	for _, action := range []struct{ tool, action string }{{"knowledge", "decide"}, {"decisions", "create"}} {
		t.Run(action.tool+"/advertised", func(t *testing.T) {
			raw, err := schemas.Read(action.tool)
			if err != nil {
				t.Fatal(err)
			}
			actions, err := paramcontract.Actions(action.tool, raw)
			if err != nil {
				t.Fatal(err)
			}
			property, _ := actions[action.action]["alternatives"].(map[string]any)
			if !reflect.DeepEqual(property["type"], []any{"array", "string"}) {
				t.Fatalf("alternatives type = %v, want array or string", property["type"])
			}
			items, _ := property["items"].(map[string]any)
			if items["type"] != "string" {
				t.Fatalf("alternatives items = %v, want strings", items)
			}
		})
		for _, input := range []string{`"a, b"`, `["a","b"]`, `" a, , b, "`, `[" a ",""," b "]`, `""`, `[]`, `42`, `true`, `{}`, `null`, `[1]`, `[null]`, `absent`} {
			t.Run(action.tool+"/"+input, func(t *testing.T) {
				p, ctx, project := newLabelsTestPlugin(t)
				raw := `{"action":"` + action.action + `","project_id":"` + project + `","title":"choice","description":"choice","rationale":"reason","decided_by":"human","alternatives":` + input + `}`
				if input == "absent" {
					raw = strings.TrimSuffix(raw, `,"alternatives":absent}`) + `}`
				}
				out, err := p.HandleRequest(ctx, action.tool, json.RawMessage(raw))
				wrong := input == "42" || input == "true" || input == "{}" || input == "null" || input == "[1]" || input == "[null]"
				if wrong {
					if err == nil || !strings.Contains(err.Error(), "INVALID_PARAMS") || !strings.Contains(err.Error(), "alternatives") {
						t.Fatalf("wrong type: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				var created struct{ ID string }
				if err = json.Unmarshal(out, &created); err != nil {
					t.Fatal(err)
				}
				out, err = p.HandleRequest(ctx, "knowledge", json.RawMessage(`{"action":"get","decision_id":"`+created.ID+`"}`))
				if err != nil {
					t.Fatal(err)
				}
				var got struct{ Alternatives []string }
				if err = json.Unmarshal(out, &got); err != nil {
					t.Fatal(err)
				}
				if input == `""` || input == `[]` || input == "absent" {
					if len(got.Alternatives) != 0 {
						t.Fatal(got.Alternatives)
					}
				} else if !reflect.DeepEqual(got.Alternatives, []string{"a", "b"}) {
					t.Fatal(got.Alternatives)
				}
			})
		}
	}
}
