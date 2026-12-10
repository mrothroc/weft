package daemonproto

import "encoding/json"

func DecodeTaskIDParams(raw json.RawMessage) (TaskIDParams, error) {
	return decodeLifecycle[TaskIDParams](raw)
}
func DecodeTaskCompleteParams(raw json.RawMessage) (TaskCompleteParams, error) {
	return decodeLifecycle[TaskCompleteParams](raw)
}
func DecodeTaskFailParams(raw json.RawMessage) (TaskFailParams, error) {
	return decodeLifecycle[TaskFailParams](raw)
}
func DecodeTaskLogProgressParams(raw json.RawMessage) (TaskLogProgressParams, error) {
	return decodeLifecycle[TaskLogProgressParams](raw)
}
func DecodeTaskCreateEscalationParams(raw json.RawMessage) (TaskCreateEscalationParams, error) {
	return decodeLifecycle[TaskCreateEscalationParams](raw)
}
func DecodeLifecycleWorkflowStateParams(raw json.RawMessage) (LifecycleWorkflowStateParams, error) {
	if err := RequireWorkflowStateFromParams(raw, "from", ""); err != nil {
		return LifecycleWorkflowStateParams{}, err
	}
	return decodeLifecycle[LifecycleWorkflowStateParams](raw)
}
func DecodeWorkSessionBeginParams(raw json.RawMessage) (WorkSessionBeginParams, error) {
	return decodeLifecycle[WorkSessionBeginParams](raw)
}
func DecodeWorkSessionBeginResult(raw json.RawMessage) (WorkSessionBeginResult, error) {
	return decodeLifecycle[WorkSessionBeginResult](raw)
}
func DecodeWorkSessionEndParams(raw json.RawMessage) (WorkSessionEndParams, error) {
	return decodeLifecycle[WorkSessionEndParams](raw)
}
