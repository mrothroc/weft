// Package mcp tests for the domain-neutral provenance reporter contract.
//
// The trick-test guard at TestProvenanceStatus_JSONFieldNames_DomainNeutral
// is the contract that protects the CORE-IS-DOMAIN-NEUTRAL invariant: no
// field NAME in ProvenanceStatus may encode SDLC vocabulary like "design".
// The plugin populates VALUES with SDLC strings — primer_status_detail
// may say "needs approved design" — but renaming "design" to "lab notebook"
// throughout the SDLC plugin must leave this struct's JSON schema unchanged.
package mcp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/provenance"
)

// TestProvenanceStatus_JSONSchema confirms every documented field marshals
// with the expected JSON key. Tests pin the contract so a rename anywhere
// in the struct fails loudly.
func TestProvenanceStatus_JSONSchema(t *testing.T) {
	row := provenance.ProvenanceStatus{
		ActiveSessionID:    "sess-1",
		TaskID:             "task-1",
		ReleaseID:          "rel-1",
		AgentID:            "agent-1",
		BaselineSHA:        "abc123",
		StartedAt:          "2026-05-31T12:00:00Z",
		PrimerStatus:       "ok",
		PrimerStatusDetail: "primer attached before session start",
		PolicyOwner:        "weft-local",
		NextAction:         "",
	}
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	wantKeys := []string{
		`"active_session_id":"sess-1"`,
		`"task_id":"task-1"`,
		`"release_id":"rel-1"`,
		`"agent_id":"agent-1"`,
		`"baseline_sha":"abc123"`,
		`"started_at":"2026-05-31T12:00:00Z"`,
		`"primer_status":"ok"`,
		`"primer_status_detail":"primer attached before session start"`,
		`"policy_owner":"weft-local"`,
	}
	got := string(data)
	for _, want := range wantKeys {
		if !strings.Contains(got, want) {
			t.Errorf("missing key %q in JSON: %s", want, got)
		}
	}
}

// TestProvenanceStatus_OmitEmpty confirms optional fields drop when empty
// (so the JSON surface stays compact when most fields are unset).
func TestProvenanceStatus_OmitEmpty(t *testing.T) {
	row := provenance.ProvenanceStatus{PrimerStatus: "no_active_session"}
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(data)
	if !strings.Contains(got, `"primer_status":"no_active_session"`) {
		t.Errorf("primer_status missing: %s", got)
	}
	for _, k := range []string{"active_session_id", "task_id", "release_id", "agent_id", "baseline_sha", "started_at", "primer_status_detail", "policy_owner", "next_action"} {
		if strings.Contains(got, `"`+k+`"`) {
			t.Errorf("expected %q omitted when empty: %s", k, got)
		}
	}
}

// TestProvenanceStatus_JSONFieldNames_DomainNeutral is the trick-test
// guard. Field NAMES (JSON keys) must never contain the substring
// "design" — the SDLC plugin populates VALUES with that vocabulary, but
// core surfaces stay neutral. If a future contributor adds
// `DesignStatus string` to ProvenanceStatus, this test fails.
//
// A "lab notebook" rename throughout the SDLC plugin must leave the auth
// status JSON schema identical. The only place SDLC strings legitimately
// appear is inside VALUES (e.g. primer_status_detail="needs approved
// design"). The test populates every field with a non-"design" value so
// the only possible source of the substring is the FIELD NAMES.
func TestProvenanceStatus_JSONFieldNames_DomainNeutral(t *testing.T) {
	row := provenance.ProvenanceStatus{
		ActiveSessionID:    "s",
		TaskID:             "t",
		ReleaseID:          "r",
		AgentID:            "a",
		BaselineSHA:        "h",
		StartedAt:          "x",
		PrimerStatus:       "ok",
		PrimerStatusDetail: "primer attached on time",
		PolicyOwner:        "p",
		NextAction:         "n",
	}
	data, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got := string(data)
	// Walk tokens, find JSON keys (string followed by `:`), assert no key
	// contains "design".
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
				t.Errorf("field name %q contains 'design' — violates domain-neutral invariant (full JSON: %s)", token, got)
			}
		}
		i = end
	}
}

// TestProvenanceStatus_ReservedPrimerStatusValues pins the documented set
// of canonical primer_status values. Adding a new value is
// additive (test still passes if added below); removing or renaming an
// existing value breaks the test and forces a doc + reporter update in
// the same PR.
func TestProvenanceStatus_ReservedPrimerStatusValues(t *testing.T) {
	cases := []struct {
		name, value string
	}{
		{"PrimerStatusOK", provenance.PrimerStatusOK},
		{"PrimerStatusMissing", provenance.PrimerStatusMissing},
		{"PrimerStatusDirtyBaseline", provenance.PrimerStatusDirtyBaseline},
		{"PrimerStatusSessionMismatch", provenance.PrimerStatusSessionMismatch},
		{"PrimerStatusNoActiveSession", provenance.PrimerStatusNoActiveSession},
		{"PrimerStatusUnknown", provenance.PrimerStatusUnknown},
	}
	wantValues := map[string]string{
		"PrimerStatusOK":              "ok",
		"PrimerStatusMissing":         "missing",
		"PrimerStatusDirtyBaseline":   "dirty_baseline",
		"PrimerStatusSessionMismatch": "session_mismatch",
		"PrimerStatusNoActiveSession": "no_active_session",
		"PrimerStatusUnknown":         "unknown",
	}
	for _, c := range cases {
		want := wantValues[c.name]
		if c.value != want {
			t.Errorf("%s = %q, want %q", c.name, c.value, want)
		}
	}
}

// fakeProvenanceReporter is a tiny stub used to confirm the interface
// is satisfiable from outside the mcp package.
type fakeProvenanceReporter struct {
	rows  []provenance.ProvenanceStatus
	owner string
	err   error
}

func (f *fakeProvenanceReporter) ActiveProvenance(_ context.Context, _ string) ([]provenance.ProvenanceStatus, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.rows, nil
}

func (f *fakeProvenanceReporter) PolicyOwner() string { return f.owner }

// TestProvenanceReporter_InterfaceSatisfiable is a compile-time check: if
// the interface drifts (method renamed or signature changed), the file
// fails to compile and the regression surfaces at CI time.
func TestProvenanceReporter_InterfaceSatisfiable(t *testing.T) {
	var _ provenance.ProvenanceReporter = (*fakeProvenanceReporter)(nil)
}
