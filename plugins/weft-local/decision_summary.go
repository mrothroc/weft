package weftlocal

import (
	"fmt"
	"strings"
	"unicode"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/textutil"
)

func pendingDecisionSummary(items []model.HumanDecisionRequest, more bool) HandlerResult {
	var out strings.Builder
	if len(items) > 0 {
		suffix := ""
		if more {
			suffix = "+"
		}
		fmt.Fprintf(&out, "Pending operator decisions (%d%s)\n", len(items), suffix)
	}
	const questionBytes = 768
	for _, item := range items {
		question := strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.IsSpace(r) {
				return ' '
			}
			return r
		}, textutil.TruncateUTF8(item.Question, questionBytes))
		if len(item.Question) > questionBytes {
			question += "…"
		}
		fmt.Fprintf(&out, "- %s [%s %s] %s\n", item.ID, item.SubjectKind, item.ProjectID, question)
	}
	control := coreplugin.CLIControl{Stdout: out.String()}
	return result(coreplugin.CLIControlEnvelope{CLI: &control})
}
