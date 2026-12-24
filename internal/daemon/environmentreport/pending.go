package environmentreport

import (
	"context"
	"errors"

	"wefthq.dev/weft/internal/daemon/escalation"
)

// PendingSource adapts a Reader to the mixed inbox projection. It pages every
// unresolved report in the authorized provider scope; an unsupported provider
// contributes no section and no error.
type PendingSource struct {
	Reader    *Reader
	ProjectID string
	PageSize  int
}

func (s PendingSource) PendingEnvironmentProblems(ctx context.Context) ([]escalation.PendingEnvironmentProblem, bool, error) {
	if s.Reader == nil || !s.Reader.Supported() {
		return nil, false, nil
	}
	limit := s.PageSize
	if limit <= 0 || limit > 100 {
		limit = 100
	}
	var items []escalation.PendingEnvironmentProblem
	after := ""
	seen := map[string]bool{}
	for {
		page, err := s.Reader.Pending(ctx, s.ProjectID, limit, after)
		if errors.Is(err, ErrUnsupported) {
			return nil, false, nil
		}
		if err != nil {
			return nil, true, err
		}
		for _, row := range page.Items {
			items = append(items, escalation.PendingEnvironmentProblem{
				Source:     row.Source,
				RunID:      row.RunID,
				Attempt:    row.Attempt,
				Execution:  row.ExecutionID,
				Generation: row.Generation,
				ProjectID:  row.ProjectID,
				TaskID:     row.TaskID,
				OccurredAt: row.OccurredAt,
				Kind:       row.Kind,
				Detail:     row.Detail,
			})
		}
		if page.Next == "" || page.Next == after || seen[page.Next] {
			break
		}
		seen[page.Next] = true
		after = page.Next
		if len(items) >= 10000 {
			return nil, true, errors.New("environment report pending inbox exceeded its bound")
		}
	}
	return items, true, nil
}
