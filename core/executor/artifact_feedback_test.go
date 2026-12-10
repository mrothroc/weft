package executor

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestArtifactTypedFindingsValidation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, fields := range []string{
		`[{"severity":"","message":"repair"}]`,
		`[{"severity":"MEDIUM","message":" "}]`,
		`[{"severity":"MEDIUM","message":"different from legacy"}]`,
	} {
		t.Run(fields, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			r := ArtifactRequest{Version: 1, Phase: "publish", OperationKey: "operation", InputDigest: "digest"}
			var a ArtifactAck
			raw := `{"version":1,"phase":"publish","binding":{},"operation_key":"operation","input_digest":"digest","stored_ref":"stored","revision":"revision","receipt":"receipt","lifecycle_acknowledged":true,"lifecycle_satisfied":true,"review":"revision_required","feedback":["repair"],"findings":` + fields + `}`
			if err := json.Unmarshal([]byte(raw), &a); err != nil {
				t.Fatal(err)
			}
			if err := ValidateArtifactAck(r, a); err == nil {
				t.Fatal("malformed typed findings accepted")
			}
		})
	}
}
func TestArtifactTypedFindingsRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	var a ArtifactAck
	raw := `{"findings":[{"severity":"MEDIUM","message":"verbatim boundary finding","category":"contract","recommendation":"Use the existing port"}],"feedback":["verbatim boundary finding"]}`
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"MEDIUM", "verbatim boundary finding", "Use the existing port"} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("typed acknowledgment dropped %q: %s", want, encoded)
		}
	}
}
