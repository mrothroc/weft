package daemonproto

import (
	"encoding/json"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func (p WorkerResolveRunBindingResult) MarshalJSON() ([]byte, error) {
	type plain WorkerResolveRunBindingResult
	version, host := public.ProcessRecoverySelection(p.ProcessDrainVersion, p.ProcessHost)
	return public.MarshalWorkerRunFrame(struct {
		plain
		ProcessDrainVersion *int                        `json:"process_drain_version,omitempty"`
		ProcessHost         *public.ProcessHostIdentity `json:"process_host,omitempty"`
		MarshalJSON         struct{}                    `json:"-"`
	}{plain: plain(p), ProcessDrainVersion: version, ProcessHost: host})
}
func (p LeaseTokenParams) MarshalJSON() ([]byte, error) {
	type plain LeaseTokenParams
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerProgressParams) MarshalJSON() ([]byte, error) {
	type plain WorkerProgressParams
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerOutputParams) MarshalJSON() ([]byte, error) {
	type plain WorkerOutputParams
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerGateEvaluationParams) MarshalJSON() ([]byte, error) {
	type plain WorkerGateEvaluationParams
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p LockParams) MarshalJSON() ([]byte, error) {
	type plain LockParams
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p BoundWorkerWorkflowStateParams) MarshalJSON() ([]byte, error) {
	type plain BoundWorkerWorkflowStateParams
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerArtifactParams) MarshalJSON() ([]byte, error) {
	type plain WorkerArtifactParams
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerArtifactResult) MarshalJSON() ([]byte, error) {
	type plain WorkerArtifactResult
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerArtifactInspectResult) MarshalJSON() ([]byte, error) {
	type plain WorkerArtifactInspectResult
	return public.MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}

func (p WorkerResolveRunBindingParams) MarshalJSON() ([]byte, error) {
	type plain WorkerResolveRunBindingParams
	version, host := public.ProcessRecoverySelection(p.ProcessDrainVersion, p.ProcessHost)
	return json.Marshal(struct {
		plain
		ProcessDrainVersion *int                        `json:"process_drain_version,omitempty"`
		ProcessHost         *public.ProcessHostIdentity `json:"process_host,omitempty"`
	}{plain: plain(p), ProcessDrainVersion: version, ProcessHost: host})
}
