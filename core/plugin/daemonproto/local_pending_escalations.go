package daemonproto

import (
	"encoding/json"
	"strings"
)

const MethodLocalPendingEscalations = "local_pending_escalations"

type LocalPendingEscalationsParams struct {
	TaskID string `json:"task_id,omitempty"`
}

func DecodeLocalPendingEscalationsParams(raw json.RawMessage) (LocalPendingEscalationsParams, error) {
	var params LocalPendingEscalationsParams
	if err := DecodeClosed(raw, &params); err != nil {
		return params, err
	}
	if strings.TrimSpace(params.TaskID) != params.TaskID {
		return params, Error("INVALID_PARAMS", "invalid task identifier")
	}
	return params, nil
}
