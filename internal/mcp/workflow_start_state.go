package mcp

import "wefthq.dev/weft/internal/daemon/dispatch"

type WorkflowStartStateRequest = dispatch.WorkflowStartStateRequest
type WorkflowStartStateAnswer = dispatch.WorkflowStartStateAnswer
type WorkflowStartStateResolver = dispatch.WorkflowStartStateResolver
type WorkflowStartStateOutcome = dispatch.WorkflowStartStateOutcome

const (
	WorkflowStartMapped              = dispatch.WorkflowStartMapped
	WorkflowStartDeclined            = dispatch.WorkflowStartDeclined
	WorkflowStartNotImplemented      = dispatch.WorkflowStartNotImplemented
	WorkflowStartMethodAbsent        = dispatch.WorkflowStartMethodAbsent
	WorkflowStartResolverUnavailable = dispatch.WorkflowStartResolverUnavailable
)

func WorkflowStartStateDisclosure(outcome WorkflowStartStateOutcome, taskID string, err error) string {
	return dispatch.WorkflowStartStateDisclosure(outcome, taskID, err)
}
