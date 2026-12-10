package schema

import "testing"

func TestSchemaExactProjection(t *testing.T) {
	for _, raw := range []string{
		`{"oneOf":[{"Properties":{"action":{"const":"run"}}}]}`,
		`{"oneOf":[{"properties":{"action":{"Const":"run"}}}]}`,
		`{"properties":{"a":{"Type":"string"}}}`,
	} {
		if _, err := ParseSchema([]byte(raw)); err == nil {
			t.Fatalf("case alias accepted: %s", raw)
		}
	}
	if _, err := ParseSchema([]byte(`{"description":"open","properties":{"x":{"type":"object","additionalProperties":true}}}`)); err != nil {
		t.Fatal(err)
	}
}
