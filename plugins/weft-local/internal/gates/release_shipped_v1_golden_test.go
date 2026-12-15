package gates

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
)

// The version 1 golden fixtures pin the exact deploy-gate result and audited
// deferral rows of the two version 1 scenarios. They were captured at the base
// commit before the version 2 policy was added. The current gate must
// reproduce them byte for byte when a release has no release_review_attempts
// row.
//
// Set WEFT_CAPTURE_V1_GOLDEN=<dir> to rewrite the fixtures. The capture path
// exists only for the historical base-commit capture; normal runs assert.

type v1Golden struct {
	Passed     bool                             `json:"passed"`
	Violations []v1GoldenViolation              `json:"violations"`
	Deferrals  []releasecode.DeferralAuditDraft `json:"deferrals"`
}

type v1GoldenViolation struct {
	Type        string `json:"type"`
	Severity    string `json:"severity"`
	Description string `json:"description"`
}

func captureV1Golden(t *testing.T, in ReleaseDeployInput) v1Golden {
	t.Helper()
	res, err := NewReleaseShippedGate().Check(context.Background(), gate.StageOutput{Data: in})
	if err != nil {
		t.Fatalf("gate check: %v", err)
	}
	_, drafts := runCodeReviewEvidenceCheck(in)
	out := v1Golden{Passed: res.Passed, Deferrals: drafts}
	for _, v := range res.Violations {
		out.Violations = append(out.Violations, v1GoldenViolation{Type: v.Type, Severity: v.Severity, Description: v.Description})
	}
	return out
}

func assertV1Golden(t *testing.T, name string, got v1Golden) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if dir := os.Getenv("WEFT_CAPTURE_V1_GOLDEN"); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil { // #nosec G703 -- test-only capture dir from WEFT_CAPTURE_V1_GOLDEN
			t.Fatal(err)
		}
		data, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), append(data, '\n'), 0o644); err != nil { // #nosec G703 -- test-only capture path
			t.Fatal(err)
		}
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v", path, err)
	}
	var want v1Golden
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatalf("decode golden %s: %v", path, err)
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("%s: version 1 behavior changed\n got: %s\nwant: %s", name, gotJSON, wantJSON)
	}
}

// approvedV1GoldenInput builds the version 1 APPROVED scenario.
func approvedV1GoldenInput(t *testing.T) ReleaseDeployInput {
	t.Helper()
	in := contractInput(contractFixture())
	in.Resolution = cleanPushedResolution(t)
	return in
}

// deferralsV1GoldenInput builds the version 1 NEEDS_REVISION + audited
// deferral scenario.
func deferralsV1GoldenInput(t *testing.T) ReleaseDeployInput {
	t.Helper()
	in := deferralGateFixture(t, "HIGH", "Code Quality", "task", "Add `TestDeferredBehavior`.", false)
	in.Resolution = cleanPushedResolution(t)
	return in
}

func TestReleaseShippedV1ApprovedUnchanged(t *testing.T) {
	assertV1Golden(t, "v1_approved.json", captureV1Golden(t, approvedV1GoldenInput(t)))
}

func TestReleaseShippedV1DeferralsUnchanged(t *testing.T) {
	assertV1Golden(t, "v1_deferrals.json", captureV1Golden(t, deferralsV1GoldenInput(t)))
}
