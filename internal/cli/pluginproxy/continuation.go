package pluginproxy

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/app"
	dispatchsvc "wefthq.dev/weft/internal/daemon/dispatch"
)

// ContinueAnswer is supplied by the CLI composition root. The placement flag
// belongs to dispatch and never enters the decisions tool contract.
var ContinueAnswer func(context.Context, string, string, string, json.RawMessage) (json.RawMessage, bool, error)

func tryContinuation(cmd *cobra.Command, tool app.ActiveBundleTool, args map[string]any) (bool, error) {
	if tool.Name != "decisions" || args["action"] != "answer" || tool.Transport == nil {
		return false, nil
	}
	id, _ := args["request_id"].(string)
	placement, _ := cmd.Flags().GetString("placement")
	var err error
	var raw json.RawMessage
	handled := false
	if placement != "" && placement != "pool" && placement != "adhoc" {
		return true, refuseInvalidInputs(cmd, tool, errors.New("placement must be adhoc or pool"))
	}
	if strings.HasPrefix(id, "r.") && ContinueAnswer != nil {
		raw, err = json.Marshal(args)
		if err == nil {
			raw, handled, err = ContinueAnswer(cmd.Context(), tool.OwnerPlugin, id, placement, raw)
		}
	}
	if err != nil {
		code, kind := "FAILED_PRECONDITION", "decision_recovery_required"
		var pe *transport.ProtocolError
		if errors.Is(err, dispatchsvc.ErrAnswerConflict) {
			code, kind = "CONFLICT", "decision_answer_conflict"
		} else if errors.As(err, &pe) {
			code = pe.Code
			if k, ok := pe.Details["error_kind"].(string); ok {
				kind = k
			}
		}
		renderOODAError(cmd.ErrOrStderr(), code, err.Error(), map[string]any{"request_id": id, "error_kind": kind}, tool.ServingIdentity)
		return true, commandFailedWithCause(code, err.Error(), err)
	}
	if !handled {
		if placement != "" {
			return true, refuseInvalidInputs(cmd, tool, errors.New("placement requires a negotiated parked run"))
		}
		return false, nil
	}
	return true, emitPluginStreams(append(raw, '\n'), nil, tool, outputPassthrough, cmd.OutOrStdout(), cmd.ErrOrStderr())
}
