// Tests for Diagnostics.WithProvenance.
//
// The WithProvenance builder is the single seam where the AuthTool
// overlays its already-fetched ProvenanceStatus rows onto the diagnostics
// record. The contract: returns a NEW Diagnostics (immutability), copies
// the slice (no aliasing), and is a no-op for empty input.

package authconfig_test

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/authconfig"
)

func TestDiagnostics_WithProvenance_AppendsRows(t *testing.T) {
	base := authconfig.Diagnostics{Mode: "basic"}
	records := []authconfig.ProvenanceRecord{
		{ActiveSessionID: "s1", PrimerStatus: "ok", PolicyOwner: "weft-local"},
		{ActiveSessionID: "s2", PrimerStatus: "missing", PolicyOwner: "weft-local"},
	}
	got := base.WithProvenance(records)
	if len(got.Provenance) != 2 {
		t.Fatalf("Provenance length = %d, want 2", len(got.Provenance))
	}
	if got.Provenance[0].ActiveSessionID != "s1" {
		t.Errorf("row 0 active_session_id = %q", got.Provenance[0].ActiveSessionID)
	}
}

func TestDiagnostics_WithProvenance_Immutable(t *testing.T) {
	base := authconfig.Diagnostics{Mode: "basic"}
	records := []authconfig.ProvenanceRecord{{PrimerStatus: "ok"}}
	overlay := base.WithProvenance(records)
	if base.Provenance != nil {
		t.Errorf("WithProvenance mutated the receiver: %v", base.Provenance)
	}
	// Mutating the returned slice must NOT affect the source slice.
	overlay.Provenance[0].PrimerStatus = "mutated"
	if records[0].PrimerStatus != "ok" {
		t.Errorf("WithProvenance aliased input slice; source mutated to %q", records[0].PrimerStatus)
	}
}

func TestDiagnostics_WithProvenance_EmptyIsNoop(t *testing.T) {
	base := authconfig.Diagnostics{Mode: "basic"}
	got := base.WithProvenance(nil)
	if got.Provenance != nil {
		t.Errorf("empty input produced non-nil Provenance: %v", got.Provenance)
	}
	got = base.WithProvenance([]authconfig.ProvenanceRecord{})
	if got.Provenance != nil {
		t.Errorf("empty slice produced non-nil Provenance: %v", got.Provenance)
	}
}

// TestProvenanceRecord_JSONSchema mirrors the equivalent test on
// internal/provenance.ProvenanceStatus — these two structs must keep matching
// JSON field names so the AuthTool's translation seam stays trivial.
func TestProvenanceRecord_JSONSchema(t *testing.T) {
	r := authconfig.ProvenanceRecord{
		ActiveSessionID:    "s",
		TaskID:             "t",
		ReleaseID:          "r",
		AgentID:            "a",
		BaselineSHA:        "h",
		StartedAt:          "ts",
		PrimerStatus:       "ok",
		PrimerStatusDetail: "d",
		PolicyOwner:        "p",
		NextAction:         "n",
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(data)
	for _, k := range []string{
		`"active_session_id"`, `"task_id"`, `"release_id"`, `"agent_id"`,
		`"baseline_sha"`, `"started_at"`, `"primer_status"`,
		`"primer_status_detail"`, `"policy_owner"`, `"next_action"`,
	} {
		if !strings.Contains(got, k) {
			t.Errorf("missing key %s in JSON: %s", k, got)
		}
	}
}

// TestProvenanceRecord_FieldNamesDomainNeutral guards the same invariant
// here as in internal/mcp/provenance_test.go: no JSON key contains
// "design".
func TestProvenanceRecord_FieldNamesDomainNeutral(t *testing.T) {
	r := authconfig.ProvenanceRecord{
		ActiveSessionID:    "s",
		TaskID:             "t",
		ReleaseID:          "r",
		AgentID:            "a",
		BaselineSHA:        "h",
		StartedAt:          "x",
		PrimerStatus:       "ok",
		PrimerStatusDetail: "neutral detail value",
		PolicyOwner:        "p",
		NextAction:         "n",
	}
	data, _ := json.Marshal(r)
	got := string(data)
	for i := 0; i+1 < len(got); i++ {
		if got[i] != '"' {
			continue
		}
		end := i + 1
		for end < len(got) && got[end] != '"' {
			end++
		}
		if end >= len(got) {
			break
		}
		token := got[i+1 : end]
		afterClose := end + 1
		if afterClose < len(got) && got[afterClose] == ':' {
			if strings.Contains(strings.ToLower(token), "design") {
				t.Errorf("field name %q contains 'design'", token)
			}
		}
		i = end
	}
}
