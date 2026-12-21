package humandecision

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

var summaryEscape = regexp.MustCompile(`(?i)escalation|[\x7f-\x9f]`)

func quoteField(value string) string {
	data, _ := json.Marshal(value)
	return summaryEscape.ReplaceAllStringFunc(string(data), func(s string) string {
		r := []rune(s)
		return fmt.Sprintf("\\u%04x%s", r[0], string(r[1:]))
	})
}

func PendingDecisionSummary(page SummaryPage) (string, error) {
	var runs, projects strings.Builder
	seen := map[string]bool{}
	blocking := 0
	for {
		rows, err := page(len(seen))
		if err != nil {
			return "", err
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			if seen[r.RequestID] || r.RequestID == "" || r.ProjectID == "" || strings.TrimSpace(r.Question) == "" {
				return "", fmt.Errorf("invalid or repeated pending request")
			}
			seen[r.RequestID] = true
			id, project, question := quoteField(r.RequestID), quoteField(r.ProjectID), quoteField(r.Question)
			switch r.SubjectKind {
			case "run":
				kind, ref := "run", r.RunID
				if ref == "" {
					kind, ref = "task", r.TaskID
				}
				if ref == "" {
					return "", fmt.Errorf("missing run subject")
				}
				blocking++
				fmt.Fprintf(&runs, "- %s [blocking · project %s · %s %s] %s\n", id, project, kind, quoteField(ref), question)
			case "project":
				fmt.Fprintf(&projects, "- %s [project %s] %s\n", id, project, question)
			default:
				return "", fmt.Errorf("unknown request subject")
			}
		}
	}
	return fmt.Sprintf("%d pending decisions, %d blocking\nFor the operator. You must not answer these questions. Ask now or finish work first.\n%s%s", len(seen), blocking, runs.String(), projects.String()), nil
}
