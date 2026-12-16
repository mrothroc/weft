package service_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

func TestCodeAttestTreatsNullFindingsAsAbsent(t *testing.T) {
	f := newAttestFixture(t)
	root := t.TempDir()
	policy := []byte(`version: 1
reviewers:
  - {id: static, kind: static}
  - {id: attest, kind: attest}
required: [static, attest]
`)
	if err := os.WriteFile(filepath.Join(root, reviewchain.PolicyPath), policy, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", reviewchain.PolicyPath}, {"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "policy"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	if _, err := f.store.UpdateRelease(f.ctx, f.release.ID, model.UpdateRelease{Labels: &[]string{"repo:" + filepath.Base(root)}}); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	f.completePriorStatic(t)
	f.admitBound(t, attestSlotID, nil)
	req := map[string]any{"action": "attest", "project_id": f.project.ID, "release_id": f.release.ID, "input_id": f.attestDigest, "reviewer_id": "reader", "reviewer_kind": "human", "disposition": "approved", "summary": "Checked all files"}
	var id string
	for _, findings := range []string{"null", "[]", ""} {
		if findings == "" {
			delete(req, "findings")
		} else {
			req["findings"] = json.RawMessage(findings)
		}
		params, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.HandleRequest(f.ctx, "code", params)
		if err != nil {
			t.Fatalf("findings %q: %v", findings, err)
		}
		var out service.CodeAttestationResult
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		if out.Result == nil || out.Result.ID == "" || out.Idempotent != (id != "") || id != "" && out.Result.ID != id {
			t.Fatalf("unexpected submission for findings %q: %s", findings, raw)
		}
		id = out.Result.ID
	}
	row, err := f.store.GetReviewResult(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if row.FindingsJSON != "[]" {
		t.Fatalf("stored findings = %q", row.FindingsJSON)
	}
}
