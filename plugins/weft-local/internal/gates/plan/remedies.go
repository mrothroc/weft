package plan

import (
	"fmt"
	"strings"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
)

func taskIDOr(value string) string {
	if strings.TrimSpace(value) == "" {
		return "<task-id>"
	}
	return value
}

func releaseIDOr(value string) string {
	if strings.TrimSpace(value) == "" {
		return "<release-id>"
	}
	return value
}

func taskUpdateRemedy(taskID, flag, value string) *coreresult.Remedy {
	return remedy.Agent(fmt.Sprintf("weft tasks update --task-id %s %s %s", taskIDOr(taskID), flag, remedy.Quote(value)))
}
