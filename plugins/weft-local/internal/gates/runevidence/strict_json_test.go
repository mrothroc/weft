package runevidence

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestEvidenceCaseVariantOverride(t *testing.T) {
	var p map[string]json.RawMessage
	if err := StrictDecode([]byte(`{"allowed":false,"ALLOWED":true}`), &p); err == nil || !strings.Contains(err.Error(), "strict-json-v1") {
		t.Fatalf("upgrade refusal required: %v", err)
	}
}
