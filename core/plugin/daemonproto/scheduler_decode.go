package daemonproto

import (
	"encoding/json"
)

func DecodeSchedulerGateEvaluationParams(raw json.RawMessage) (SchedulerGateEvaluationParams, error) {
	return DecodeLifecycle[SchedulerGateEvaluationParams](raw, schedulerLifecycleValid)
}
