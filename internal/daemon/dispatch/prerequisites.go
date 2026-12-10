package dispatch

import (
	"fmt"
	"sort"
	"strings"
)

func FormatDispatchBlocked(result PrerequisiteResult) string {
	reason := strings.TrimSpace(result.Reason)
	if reason == "" {
		reason = "prerequisite policy rejected dispatch"
	}
	if len(result.RequiredPrimers) == 0 {
		return fmt.Sprintf("dispatch blocked: %s", reason)
	}
	primers := make([]PrimerRef, len(result.RequiredPrimers))
	copy(primers, result.RequiredPrimers)
	sort.Slice(primers, func(i, j int) bool {
		if primers[i].Type != primers[j].Type {
			return primers[i].Type < primers[j].Type
		}
		return primers[i].State < primers[j].State
	})
	parts := make([]string, 0, len(primers))
	for _, p := range primers {
		parts = append(parts, fmt.Sprintf("type=%s state=%s", p.Type, p.State))
	}
	return fmt.Sprintf("dispatch blocked: %s\nrequired primers: %s", reason, strings.Join(parts, ", "))
}
