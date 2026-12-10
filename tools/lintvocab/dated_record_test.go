package lintvocab

import "testing"

func TestDatedRecordReason_MatchesRecordFamilies(t *testing.T) {
	for _, rel := range []string{
		"docs/adr/0001-design-primer-authorship-continuity.md",
		"docs/superpowers/specs/2026-04-07-local-worker-queue-separation-design.md",
		"docs/specs/2026-05-20-cloud-design-review-contract.md",
		"docs/audits/2026-09-17-ci-comment-sweep.md",
		"docs/audits/v7.17-weft-local-field-diff.md",
	} {
		if reason, ok := DatedRecordReason(rel); !ok || reason == "" {
			t.Errorf("DatedRecordReason(%q) = (%q, %v), want a dated record with a reason", rel, reason, ok)
		}
	}
}

// TestDatedRecordReason_LiveDocsAreNotRecords pins the boundary: an undated
// spec, a design doc, a nested path and live docs are scanned, not exempt.
func TestDatedRecordReason_LiveDocsAreNotRecords(t *testing.T) {
	for _, rel := range []string{
		"docs/specs/v8.3-cli-mcp-routing-contract.md",
		"docs/design/v8.5-entity-provider-facade.md",
		"docs/architecture/daemon-stdio-protocol.md",
		"docs/adr/sub/dir.md",
		"docs/superpowers/specs/notes.md",
		"README.md",
		"internal/plugin/bundled/staged/weft-local/docs/release-planning.md",
	} {
		if reason, ok := DatedRecordReason(rel); ok {
			t.Errorf("DatedRecordReason(%q) = (%q, true), want a live doc", rel, reason)
		}
	}
}

// TestDatedRecordPatterns_Pinned keeps the class short; widening it exempts
// documents from every guard that shares it.
func TestDatedRecordPatterns_Pinned(t *testing.T) {
	want := map[string]bool{
		"docs/adr/*.md":    true,
		"docs/audits/*.md": true,
		"docs/specs/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]-*.md":             true,
		"docs/superpowers/specs/[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]-*.md": true,
	}
	got := DatedRecordPatterns()
	if len(got) != len(want) {
		t.Fatalf("DatedRecordPatterns() has %d entries, want %d: %v", len(got), len(want), got)
	}
	for _, p := range got {
		if !want[p.Pattern] || p.Reason == "" {
			t.Errorf("unexpected or unreasoned pattern %+v", p)
		}
	}
}
