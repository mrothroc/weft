// Tests for the agent-workflow-gates docs topic.
//
// The topic explains the shipped design-before-implementation order, what
// each SDLC plugin actually enforces, the PrimerStatus value set, and the
// conditional work-session provenance capability. The tests pin five contracts:
//
//  1. The topic is registered in coreTopics (visible from `docs action=list`).
//  2. The topic's content contains the expected anchors so operators
//     looking for "primer_status" land on the
//     right section.
//  3. The field-reference sections contain no JSON keys that encode
//     SDLC vocabulary (domain-neutral trick-test guard).
//  4. The topic makes no enforcement claim the product does not keep.
//  5. The topic still names the enforcement each plugin DOES perform.
package docs

import (
	"strings"
	"testing"
)

const agentWorkflowGatesTopic = "agent-workflow-gates"

func TestCoreTopic_AgentWorkflowGates_Registered(t *testing.T) {
	all := Topics()
	found := false
	for _, topic := range all {
		if topic.Name == agentWorkflowGatesTopic {
			found = true
			if topic.Description == "" {
				t.Errorf("topic %q has empty description", agentWorkflowGatesTopic)
			}
			break
		}
	}
	if !found {
		t.Errorf("topic %q not registered in coreTopics", agentWorkflowGatesTopic)
	}
}

func TestCoreTopic_AgentWorkflowGates_HasContent(t *testing.T) {
	content, ok := Get(agentWorkflowGatesTopic, "")
	if !ok {
		t.Fatalf("Get(%q) returned not-found", agentWorkflowGatesTopic)
	}
	if len(content) < 1000 {
		t.Errorf("content suspiciously short: %d bytes", len(content))
	}
}

func TestCoreTopic_AgentWorkflowGates_ContainsExpectedAnchors(t *testing.T) {
	content, ok := Get(agentWorkflowGatesTopic, "")
	if !ok {
		t.Fatalf("Get returned not-found")
	}

	// Anchors agents need to find when grepping the doc for specific
	// vocabulary. Each one is a hard contract — removing it requires
	// updating this test deliberately.
	anchors := []string{
		// Status surface field names (must appear so the doc is the
		// canonical reference for these JSON keys).
		"primer_status",
		"next_action",
		"policy_owner",
		"baseline_sha",
		"active_session_id",
		// PrimerStatus values (canonical set).
		"`ok`",
		"`missing`",
		"`dirty_baseline`",
		"`session_mismatch`",
		"`no_active_session`",
		// Non-bypass + context-primer principle.
		"do not split design and implementation", // lower-cased substring search
		"context primer",
		// Cross-references.
		"design-documents",
		"verification-pipeline",
	}
	lower := strings.ToLower(content)
	for _, a := range anchors {
		needle := strings.ToLower(a)
		if !strings.Contains(lower, needle) {
			t.Errorf("missing anchor %q in agent-workflow-gates.md", a)
		}
	}
}

// TestCoreTopic_AgentWorkflowGates_FieldNamesDomainNeutral parses the
// doc's "Field reference" table for JSON keys and asserts none contain
// SDLC vocabulary like "design". The trick-test guard for the
// CORE-IS-DOMAIN-NEUTRAL invariant in markdown form.
//
// Looks for the markdown pattern `\| \`<key>\` \|` (table rows). Tables
// in this doc use backtick-wrapped keys consistently.
func TestCoreTopic_AgentWorkflowGates_FieldNamesDomainNeutral(t *testing.T) {
	content, ok := Get(agentWorkflowGatesTopic, "")
	if !ok {
		t.Fatalf("Get returned not-found")
	}
	// Walk the markdown looking for `\`<token>\`` patterns inside table
	// rows that look like field-reference rows (start with `| \``).
	lines := strings.Split(content, "\n")
	for i, line := range lines {
		l := strings.TrimSpace(line)
		if !strings.HasPrefix(l, "| `") {
			continue
		}
		// First column ends at the next `|` after the opening backtick.
		open := strings.Index(l, "`")
		if open < 0 {
			continue
		}
		closeBT := strings.Index(l[open+1:], "`")
		if closeBT < 0 {
			continue
		}
		key := l[open+1 : open+1+closeBT]
		// Skip the markdown table header separator and obviously-not-keys.
		if key == "" || strings.Contains(key, " ") {
			continue
		}
		// Skip rows where the "key" is actually a status value rather than
		// a field name. Status values are documented in a separate table
		// (PrimerStatus values); they may include words like "design" in
		// VALUES like "needs approved design" — but those appear in
		// detail-text rows, not the field-reference column. The field-
		// reference table's keys are snake_case identifiers (active_session_id,
		// primer_status, etc.). PrimerStatus values are short single-word
		// constants (ok, missing, dirty_baseline,
		// session_mismatch, no_active_session). Filter by checking for
		// underscore-or-snake-case identifier pattern.
		if !looksLikeIdentifier(key) {
			continue
		}
		if strings.Contains(strings.ToLower(key), "design") {
			t.Errorf("line %d: field-reference key %q contains 'design' — violates domain-neutral invariant: %s", i+1, key, l)
		}
	}
}

// TestCoreTopic_AgentWorkflowGates_NoFalseEnforcementClaims pins a
// correction. The topic previously asserted, unconditionally and for every
// plugin, that the primer-before-work invariant was gate-enforced. It is
// not. No shipped mode compares a primer's attachment timestamp against a
// work-session start timestamp:
//
//   - the installed cloud plugin serves no active_provenance method,
//     stores no primer refs on its work sessions, gates completion on a
//     needs-design ORIGIN in durable status history instead, and emits
//     no primer subcheck from release_shipped;
//   - weft-local derives required primer kinds from the task's CURRENT
//     state, which is never a design state at completion time, and no
//     shipped workflow attaches a primer ref to a session at all.
//
// Each string below is a phrase the old text used to make a promise the
// product does not keep. Restoring any of them re-creates the defect —
// operators relied on this text and a coordinator lost real time to it.
// If enforcement is ever genuinely implemented, delete the specific
// entry here IN THE SAME CHANGE that lands the enforcing code, and
// point this comment at it.
func TestCoreTopic_AgentWorkflowGates_NoFalseEnforcementClaims(t *testing.T) {
	content, ok := Get(agentWorkflowGatesTopic, "")
	if !ok {
		t.Fatalf("Get returned not-found")
	}
	// Collapse whitespace runs before matching: the doc is hard-wrapped, so
	// a phrase assertion sensitive to where the wrap lands is a false
	// negative waiting to happen.
	lower := strings.Join(strings.Fields(strings.ToLower(content)), " ")

	forbidden := []struct {
		phrase string
		why    string
	}{
		{"primer was attached before session start", "no completion gate performs this check in any shipped mode"},
		{"reject any primer attached after the session began", "no gate at completion, review, or deploy time observes attachment ordering"},
		{"aggregates per-task primer verdicts", "the cloud release_shipped composite emits no provenance subcheck"},
		{"always present when reporter is wired", "the reporter is not wired under the installed cloud plugin, which serves no active_provenance"},
		{"attaches the primer reference", "tasks action=claim opens a work session but attaches no primer ref"},
	}
	for _, f := range forbidden {
		if strings.Contains(lower, f.phrase) {
			t.Errorf("agent-workflow-gates.md contains retired false assurance %q: %s", f.phrase, f.why)
		}
	}
}

// TestCoreTopic_AgentWorkflowGates_StatesRealEnforcement is the positive
// half of the pair above. Removing a false claim is only half the fix:
// the topic must still tell an operator what DOES block, and name the
// code that blocks it, or the correction just replaces over-promising
// with silence.
func TestCoreTopic_AgentWorkflowGates_StatesRealEnforcement(t *testing.T) {
	content, ok := Get(agentWorkflowGatesTopic, "")
	if !ok {
		t.Fatalf("Get returned not-found")
	}
	lower := strings.Join(strings.Fields(strings.ToLower(content)), " ")

	required := []struct {
		phrase string
		why    string
	}{
		{"preconditions.go", "weft-local's implementation-start design gate must be named so operators can read it"},
		{"prerequisite_policy.go", "weft-local's real claim-time gate must be named"},
		{"what is not enforced today", "the explicit non-enforcement section is the load-bearing correction"},
		{"status view, not a second completion or deploy gate", "the local reporter must not be described as another enforcement boundary"},
		{"absence of provenance fields is not evidence", "a missing status field must never be read as a pass"},
		{"claimable", "the shipped workflow makes the design state claimable; the order follows from that"},
	}
	for _, r := range required {
		if !strings.Contains(lower, r.phrase) {
			t.Errorf("agent-workflow-gates.md is missing required truth anchor %q: %s", r.phrase, r.why)
		}
	}
}

// looksLikeIdentifier reports whether s matches a snake_case JSON key.
// Used to filter the field-reference table from the PrimerStatus values
// table (whose first column is the value string, not an identifier).
func looksLikeIdentifier(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_':
		default:
			return false
		}
	}
	// Heuristic: identifiers in the field-reference table contain at
	// least one underscore. PrimerStatus values use underscore too
	// (dirty_baseline, no_active_session) — but they're VALUES, and the
	// outer check confirms they don't contain "design". Both cases
	// remain safe.
	return true
}
