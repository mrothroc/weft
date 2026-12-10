package weftlocal

import (
	"encoding/json"

	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

// Decode optional action context, preserving the difference between an absent
// string and an explicitly supplied blank one.
func decodeReleaseAdditionApproval(by, reason json.RawMessage) (taskpolicy.ReleaseAdditionApproval, error) {
	var approval taskpolicy.ReleaseAdditionApproval
	for _, field := range []struct {
		name   string
		raw    json.RawMessage
		target **string
	}{
		{taskpolicy.ReleaseAdditionApprover, by, &approval.ApprovedBy},
		{taskpolicy.ReleaseAdditionReason, reason, &approval.Reason},
	} {
		if len(field.raw) != 0 && json.Unmarshal(field.raw, field.target) != nil {
			return approval, invalidParams("%s must be a string", field.name)
		}
	}
	return approval, nil
}
