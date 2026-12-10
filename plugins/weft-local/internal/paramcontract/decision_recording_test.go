package paramcontract

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestReadDecisionRecordingFailsClosed(t *testing.T) {
	for _, tc := range []struct{ name, data, diagnostic string }{
		{"missing", "", "file does not exist"},
		{"malformed", "{", "decision_recording.json"},
		{"empty_required", `{"required":[],"enums":{}}`, "no required payload fields"},
		{"missing_enums", `{"required":["title"]}`, "no enums object"},
		{"empty_enum", `{"required":["title"],"enums":{"type":[]}}`, "empty enum"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := fstest.MapFS{}
			if tc.data != "" {
				files["decision_recording.json"] = &fstest.MapFile{Data: []byte(tc.data)}
			}
			if policy, err := readDecisionRecording(files); err == nil || !strings.Contains(err.Error(), tc.diagnostic) || len(policy.Required) != 0 {
				t.Fatalf("policy = %+v, error = %v, want unavailable policy with %q", policy, err, tc.diagnostic)
			}
		})
	}
}
