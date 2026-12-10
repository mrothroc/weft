package pluginadapter

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/model"
)

// wireProject preserves the intersection represented by the internal query
// fields. The public storage protocol accepts a single project, not an internal
// resolved set. Never replace an unrepresentable union with all_projects or
// concatenate separately paginated queries. SQLite handles those unions natively.
func wireProject(project string, ids []string) (selected string, empty bool, err error) {
	if ids == nil {
		return project, false, nil
	}
	if len(ids) == 0 {
		return "", true, nil
	}
	unique := map[string]bool{}
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			return "", false, fmt.Errorf("blank resolved project cannot be represented on the storage wire: %w", model.ErrServiceUnavailable)
		}
		unique[id] = true
	}
	if project != "" {
		return project, !unique[project], nil
	}
	if len(unique) > 1 {
		return "", false, fmt.Errorf("resolved project union is unsupported by the single-project storage wire: %w", model.ErrServiceUnavailable)
	}
	return ids[0], false, nil
}
