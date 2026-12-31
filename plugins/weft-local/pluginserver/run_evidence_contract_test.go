package pluginserver

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/evidencefixture"
)

func TestManagedEnvelopeStrictTypes(t *testing.T) {
	t.Parallel()
	ref := `{"repository_common_dir":"/tmp/repository.git","branch":"refs/heads/weft/lease/fixture","base_commit":"` + strings.Repeat("a", 40) + `","head_commit":"` + strings.Repeat("a", 40) + `"}`
	snapshot := `{"managed":true,"dirty":false,"result_ref":` + ref + `}`
	valid := `{"workspace_managed":true,"workspace_snapshot":` + snapshot + `,"artifact":{"no_change":` + evidencefixture.ValidRunEvidencePayload + `}}`
	input, err := decodeWorkflowGateEvidence([]byte(valid), nil)
	if err != nil || input.WorkspaceSnapshot == nil {
		t.Fatalf("structured envelope: %+v %v", input, err)
	}
	if _, ok := input.Artifact.(json.RawMessage); !ok {
		t.Fatalf("artifact lost raw closed-object schema: %T", input.Artifact)
	}
	// Round-trip the worker's own JSON tags through the closed plugin schema.
	want := *input.WorkspaceSnapshot
	want.CheckoutCommonDir = filepath.Join(t.TempDir(), "execution.git")
	input.WorkspaceSnapshot = &want
	rawPrivate, err := workflowGateEvidenceBytes(input)
	if err != nil {
		t.Fatal(err)
	}
	private, err := decodeWorkflowGateEvidence(rawPrivate, nil)
	if err != nil || private.WorkspaceSnapshot == nil || *private.WorkspaceSnapshot != want {
		t.Fatalf("private snapshot: %+v %v", private, err)
	}
	for _, value := range []string{`null`, `false`, `""`, `"execution.git"`} {
		raw := strings.Replace(valid, `"dirty":false`, `"dirty":false,"checkout_common_dir":`+value, 1)
		if _, err := decodeWorkflowGateEvidence([]byte(raw), nil); err == nil {
			t.Errorf("invalid checkout_common_dir accepted: %s", value)
		}
	}
	for _, raw := range []string{
		strings.Replace(string(rawPrivate), `"managed":true`, `"managed":false`, 1),
		strings.Replace(string(rawPrivate), `"checkout_common_dir":`, `"extra":1,"checkout_common_dir":`, 1),
		`{"workspace_managed":true}`, `{"workspace_managed":true,"workspace_snapshot":null}`,
		`{"workspace_managed":"true"}`, `{"workspace_managed":null}`, `{"workspace_snapshot":` + snapshot + `}`,
		strings.Replace(valid, `"dirty":false`, `"dirty":null`, 1),
		strings.Replace(valid, `"dirty":false`, `"Dirty":false`, 1),
		strings.Replace(valid, `"dirty":false,`, ``, 1),
		strings.Replace(valid, `"managed":true`, `"managed":false`, 1),
		strings.Replace(valid, `"result_ref":`, `"unknown":1,"result_ref":`, 1),
		strings.Replace(valid, `"branch":`, `"extra":1,"branch":`, 1),
		strings.Replace(valid, `"workspace_managed":true`, `"workspace_managed":true,"workspace_managed":false`, 1),
	} {
		if _, err := decodeWorkflowGateEvidence([]byte(raw), nil); err == nil {
			t.Errorf("malformed envelope accepted: %s", raw)
		}
	}
	for _, name := range []string{"verification", "acceptance_check", "docs_current"} {
		if err := validateGateEvidence(name, []byte(`{"workspace_managed":true}`)); err == nil {
			t.Errorf("%s downgraded missing snapshot", name)
		}
	}
}
