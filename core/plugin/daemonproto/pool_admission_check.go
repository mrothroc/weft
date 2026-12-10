package daemonproto

import "encoding/json"

const (
	MethodPoolAdmissionCheck     = "pool_admission_check"
	CapabilityPoolAdmissionCheck = "daemon:pool-admission-check"
)

type PoolAdmissionCheckParams struct {
	Version                   int    `json:"version"`
	Placement                 string `json:"placement"`
	TaskID                    string `json:"task_id"`
	AdmissionKey              string `json:"admission_key"`
	ExpectedProviderNamespace string `json:"expected_provider_namespace"`
}

type PoolAdmissionCheckResult struct {
	PoolAdmissionCheckParams
	MayBegin bool   `json:"may_begin"`
	Reason   string `json:"reason,omitempty"`
}

func DecodePoolAdmissionCheckParams(raw json.RawMessage) (PoolAdmissionCheckParams, error) {
	return DecodeLifecycle[PoolAdmissionCheckParams](raw, func(value any) (bool, bool) {
		p := value.(PoolAdmissionCheckParams)
		return p.Version == 1 && p.Placement == "pool" && ValidLifecycleID(p.TaskID) &&
			ValidLifecycleID(p.AdmissionKey) && ValidLifecycleID(p.ExpectedProviderNamespace), true
	})
}

func DecodePoolAdmissionCheckResult(raw json.RawMessage, expected PoolAdmissionCheckParams) (PoolAdmissionCheckResult, error) {
	return DecodeLifecycle[PoolAdmissionCheckResult](raw, func(value any) (bool, bool) {
		p := value.(PoolAdmissionCheckResult)
		return p.PoolAdmissionCheckParams == expected &&
			(p.MayBegin && p.Reason == "" || !p.MayBegin && ValidDispatchAdmissionPolicyReason(p.Reason)), true
	})
}
