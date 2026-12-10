package mcp_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestNoSDLCVocabularyInHostGuidance is the R2 regression guard for the
// host-surface guidance migration (task: make host surface metadata-driven). It
// asserts that no SDLC entity command builder, lifecycle-status guidance branch,
// or workflow-specific next-step text appears as hardcoded guidance content in
// the internal/mcp host package. All SDLC guidance content was moved into the
// weft-local plugin (plugins/weft-local/guidance); internal/mcp must retain only
// the neutral guidance mechanism (PatternGuidance/ActionStep types, Step,
// ToolCmd, GuidedResult) plus neutral host infrastructure (daemon/escalation
// hints, the daemon-queue lifecycle, and the task-event terminal-status set).
//
// If this test fails, SDLC guidance vocabulary has leaked back into the host.
// Move the offending guidance text into plugins/weft-local/guidance instead of
// naming SDLC entities/statuses in internal/mcp.
//
// SCOPE NOTE: the capability-gating manifest (gating_manifest.go) is a separate
// concern — it maps every tool action (including SDLC ones) to a capability
// token and carries its own neutrality story. It is intentionally NOT covered
// by this guard; its migration is tracked separately.
func TestNoSDLCVocabularyInHostGuidance(t *testing.T) {
	// SDLC guidance vocabulary that must NOT appear as hardcoded guidance
	// content in internal/mcp source. Matched as whole words / phrases.
	forbidden := []*regexp.Regexp{
		regexp.MustCompile(`\bneeds_design\b`),
		regexp.MustCompile(`\bready_for_implementation\b`),
		regexp.MustCompile(`\bdesign_review\b`),
		// SDLC entity command builders — these moved to the plugin.
		regexp.MustCompile(`\bdesignCmd\b`),
		regexp.MustCompile(`\bepicCmd\b`),
		regexp.MustCompile(`\bjourneyCmd\b`),
		regexp.MustCompile(`\breleaseCmd\b`),
		regexp.MustCompile(`\bdesignStoreCmd\b`),
		// SDLC guidance entrypoints — these moved to the plugin.
		regexp.MustCompile(`\b(?:ReleaseStatusGuidance|ReleaseCreateGuidance|ClaimGuidance|RevisionGuidance|ProgressGuidance|CompletionGuidance|ProjectCreateGuidance|EpicCreateGuidance|JourneyCreateGuidance|TaskCreateGuidance|DesignCreateGuidance|ReleaseTaskGuidance|ReleaseReadyForReviewGuidance|UnreviewedDeployedReleaseHint|ReleaseNotInProgressHint)\b`),
	}

	// gatingManifestFile carries the capability-gating manifest, a separate
	// concern (see SCOPE NOTE) that legitimately references SDLC action names.
	const gatingManifestFile = "gating_manifest.go"

	dir := "."
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read internal/mcp dir: %v", err)
	}

	var violations []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") {
			continue
		}
		// Skip test files: they legitimately reference SDLC vocabulary when
		// exercising plugin tools through the neutral host primitives.
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		if name == gatingManifestFile {
			continue
		}

		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}

		for lineNum, line := range strings.Split(string(data), "\n") {
			for _, re := range forbidden {
				if re.MatchString(line) {
					violations = append(violations, formatViolation(name, lineNum+1, re.String(), line))
				}
			}
		}
	}

	if len(violations) > 0 {
		t.Fatalf("SDLC guidance vocabulary leaked into internal/mcp — move it to plugins/weft-local/guidance:\n%s",
			strings.Join(violations, "\n"))
	}
}

func formatViolation(file string, line int, pattern, text string) string {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) > 120 {
		trimmed = trimmed[:120] + "..."
	}
	return file + ":" + strconv.Itoa(line) + " matches /" + pattern + "/ : " + trimmed
}
