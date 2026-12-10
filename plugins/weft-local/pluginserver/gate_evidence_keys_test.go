package pluginserver

import (
	"reflect"
	"testing"
)

type embeddedKeyEvidence struct {
	Known string `json:"known"`
}

func TestEvidenceKeysFollowDTO(t *testing.T) {
	t.Parallel()
	var input struct {
		embeddedKeyEvidence
		Ignored  string `json:"-"`
		Untagged string
	}
	got := evidenceJSONFields(reflect.TypeOf(input))
	want := map[string]bool{"known": true, "Untagged": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("evidence keys = %v, want encoding/json selected keys %v", got, want)
	}
}
