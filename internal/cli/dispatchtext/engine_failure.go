// Package dispatchtext formats foreground dispatch output.
package dispatchtext

import (
	"fmt"

	"wefthq.dev/weft/core/executor"
)

// EngineFailureLine keeps the legacy field names for retained diagnostics.
func EngineFailureLine(d executor.FailureDiagnostic) string {
	return fmt.Sprintf("engine_failure reason=%q stderr_tail=%q stderr_truncated=%t\n", d.Reason, d.Message, d.MessageTruncated)
}
