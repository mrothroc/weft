package executortest

import (
	"encoding/json"
	"fmt"
	"strings"
)

const PiHeader = `{"type":"session","version":3,"id":"fixture-session"}` + "\n"
const PiSettled = `{"type":"agent_settled","aborted":false}` + "\n"

// PiMessage follows the final assistant message shape emitted in JSON mode.
func PiMessage(stop, reply, failure string) string {
	text, _ := json.Marshal(reply)
	errorText, _ := json.Marshal(failure)
	return fmt.Sprintf(`{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":%s}],"stopReason":%q,"errorMessage":%s,"responseId":"fixture-response","usage":{"input":420,"output":3}}}`+"\n", text, stop, errorText)
}

func PiSuccess(reply string) string {
	return PiHeader + PiMessage("stop", reply, "") + PiSettled
}

// PiStreamScript emits JSONL using only a shell builtin, so fixtures that
// observe a single process do not introduce a separate writer process.
func PiStreamScript(stream string) string {
	return "printf '%s' '" + strings.ReplaceAll(stream, "'", "'\\''") + "'\n"
}
