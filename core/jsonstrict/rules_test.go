package jsonstrict

import "testing"

func TestKnownRule(t *testing.T) {
	for _, rule := range []string{"size", "invalid_utf8", "single_value", "max_depth", "syntax", "exact_duplicate", "fold_duplicate", "destination", "conversion", "custom_representation", "unknown_field", "field_case", "map_key_type", "object"} {
		if !KnownRule(rule) {
			t.Fatalf("KnownRule(%q) = false, want true", rule)
		}
	}
	for _, rule := range []string{"", "unknown", "value=secret", "required_field", "unknown-field"} {
		if KnownRule(rule) {
			t.Fatalf("KnownRule(%q) = true, want false", rule)
		}
	}
}

func TestValidPath(t *testing.T) {
	for _, path := range []string{"$", "$.gate", "$.gate.reviewed_head", "$.gate.disputes[0].path", "$[0]", "$.a-b_c9"} {
		if !ValidPath(path) {
			t.Fatalf("ValidPath(%q) = false, want true", path)
		}
	}
	for _, path := range []string{"", "gate", "$.", "$..gate", "$[", "$[]", "$.gate[0", "$.gate[x]", "$.gate value", "$.gate\nsecret", "$.[0]"} {
		if ValidPath(path) {
			t.Fatalf("ValidPath(%q) = true, want false", path)
		}
	}
}
