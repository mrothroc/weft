package embeddedstorage

import (
	"encoding/json"
	"testing"
)

// TestReleaseUpdateRequestBypassWirePin freezes the storage-protocol wire
// contract for the explicit release-transition bypass fields. The context-key
// fallback was removed, so these request-body fields are the ONLY carrier of
// operator bypass intent across the storage protocol — renaming or dropping a
// JSON tag would silently disable an operator escape hatch (or, worse, make a
// bare force succeed where it must fail closed). If this test fails, you are
// changing the wire contract: update the host/clients and the docs in the
// same change, and keep the fields explicit.
func TestReleaseUpdateRequestBypassWirePin(t *testing.T) {
	payload := `{
		"entity": "releases",
		"id": "rel-1",
		"body": {"status": "deployed"},
		"force": true,
		"allow_skip_code_review": true,
		"operator": "op-1",
		"bypass_reason": "pinned"
	}`

	var req releaseUpdateRequest
	if err := json.Unmarshal([]byte(payload), &req); err != nil {
		t.Fatalf("unmarshal releaseUpdateRequest: %v", err)
	}

	if !req.Force {
		t.Error("force JSON tag did not decode into Force")
	}
	if !req.AllowSkipCodeReview {
		t.Error("allow_skip_code_review JSON tag did not decode into AllowSkipCodeReview")
	}
	if req.Operator != "op-1" {
		t.Errorf("operator = %q, want op-1", req.Operator)
	}
	if req.BypassReason != "pinned" {
		t.Errorf("bypass_reason = %q, want pinned", req.BypassReason)
	}

	// Round-trip: the same four fields must serialize back under the same
	// tags (omitempty drops them when zero — the normal path stays clean).
	out, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal releaseUpdateRequest: %v", err)
	}
	var wire map[string]any
	if err := json.Unmarshal(out, &wire); err != nil {
		t.Fatalf("unmarshal round-trip: %v", err)
	}
	for _, key := range []string{"force", "allow_skip_code_review", "operator", "bypass_reason"} {
		if _, ok := wire[key]; !ok {
			t.Errorf("round-trip wire payload missing %q", key)
		}
	}
}
