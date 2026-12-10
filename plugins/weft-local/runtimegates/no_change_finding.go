package runtimegates

import (
	"strconv"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/runevidence"
	"wefthq.dev/weft/plugins/weft-local/internal/textutil"
)

const noChangeTruncated = "…[truncated]"

// Keep the reason to one quarter of its input bound so checks remain visible.
// The whole finding reuses the payload byte limit, including after escaping:
// controls can expand substantially, and must not inflate the run's output.
const noChangeFindingReasonBytes = gatecatalog.NoChangeReasonBytes / 4

func noChangeFindingMessage(payload *runevidence.Payload) string {
	// Escape at the source as well as at the CLI's quoted rendering boundary;
	// other finding consumers must also receive control-free display data.
	escape := func(s string) string {
		quoted := strconv.Quote(s)
		return quoted[1 : len(quoted)-1]
	}
	var message strings.Builder
	message.WriteString("Executor declared no change: ")
	message.WriteString(truncateNoChangeText(escape(payload.Reason), noChangeFindingReasonBytes))
	message.WriteString(" | checks: ")
	for i, check := range payload.Checks {
		if i > 0 {
			message.WriteString("; ")
		}
		message.WriteString(escape(check.Name))
		message.WriteString(": ")
		message.WriteString(escape(check.Result))
	}
	return truncateNoChangeText(message.String(), gatecatalog.NoChangePayloadBytes)
}

func truncateNoChangeText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	// Without room for the marker, bound strictly and never exceed the limit.
	if limit <= len(noChangeTruncated) {
		return textutil.TruncateUTF8(text, limit)
	}
	return textutil.TruncateUTF8(text, limit-len(noChangeTruncated)) + noChangeTruncated
}
