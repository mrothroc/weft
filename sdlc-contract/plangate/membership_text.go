package plangate

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"
)

// ReleaseLabelIDs returns sorted, distinct release IDs to resolve from a task description.
func ReleaseLabelIDs(description string) []string {
	ids := make(map[string]struct{})
	for _, line := range nonFencedLines(description) {
		if id := releaseLabelID(trimHorizontal(line)); id != "" {
			ids[id] = struct{}{}
		}
	}
	return slices.Sorted(maps.Keys(ids))
}

func releaseLabelID(line string) string {
	value, ok := strings.CutPrefix(line, "Release:")
	if !ok {
		return ""
	}
	id := trimHorizontal(value)
	if id == "Backlog" || strings.IndexFunc(id, func(r rune) bool {
		return unicode.IsSpace(r) || r == '`' || r == '\'' || r == '"'
	}) >= 0 {
		return ""
	}
	return id
}

func staleMembershipCue(description string, graph Graph) string {
	for _, text := range nonFencedLines(description) {
		line := trimHorizontal(text)
		switch line {
		case "Backlog", "Release: Backlog", "not in any release", "not in any release.":
			return line
		}
		if graph.ReleaseIDsKnown {
			id := releaseLabelID(line)
			if id != "" && id != graph.ReleaseID && slices.Contains(graph.KnownReleaseIDs, id) {
				return line
			}
		}
	}
	return ""
}

func staleMembershipFindings(graph Graph, tasks []Task) []Finding {
	var findings []Finding
	for _, task := range tasks {
		if cue := staleMembershipCue(task.Description, graph); cue != "" {
			findings = append(findings, newFinding(RuleStaleMembershipText, []string{task.ID},
				fmt.Sprintf("Task %s is assigned to release %s but its description contains %q.", task.ID, graph.ReleaseID, cue),
				"Reconcile the description with the task's stored release membership."))
		}
	}
	return findings
}
