package plugin

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestConfigSnapshotJSONRoundTrip(t *testing.T) {
	// Precedence is applied before snapshot creation. The snapshot should retain
	// only the already-resolved values and do no lookup-time layering.
	resolvedStrings := map[string]string{
		"auth.api_url":     "https://env.example.com",
		"auth.web_app_url": "https://project.example.com",
		"process":          "software-engineering",
	}
	resolvedSlices := map[string][]string{
		"review_roots":     {"/repo", "/shared"},
		"plugins_disabled": {"legacy"},
	}

	encoded, err := json.Marshal(NewConfigSnapshot(resolvedStrings, resolvedSlices))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}

	var got ConfigSnapshot
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}

	if got.String("auth.api_url") != "https://env.example.com" {
		t.Errorf("auth.api_url = %q", got.String("auth.api_url"))
	}
	if got.String("auth.web_app_url") != "https://project.example.com" {
		t.Errorf("auth.web_app_url = %q", got.String("auth.web_app_url"))
	}
	if roots := got.StringSlice("review_roots"); !reflect.DeepEqual(roots, []string{"/repo", "/shared"}) {
		t.Errorf("review_roots = %#v", roots)
	}
	if !got.Has("plugins_disabled") {
		t.Error("Has(plugins_disabled) = false, want true")
	}
	if got.Has("missing") {
		t.Error("Has(missing) = true, want false")
	}
}
