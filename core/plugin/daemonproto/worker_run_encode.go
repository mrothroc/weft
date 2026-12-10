package daemonproto

import (
	"encoding/json"
	"wefthq.dev/weft/core/executor"
)

// MarshalWorkerRunFrame derives framing from the captured representation. It
// never enriches a keyless acquisition. V1 bytes and optional version presence
// remain unchanged; key-bearing bindings always encode the required version.
func MarshalWorkerRunFrame(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var run executor.RunBinding
	if binding, ok := fields["run_binding"]; ok {
		if err = json.Unmarshal(binding, &run); err != nil {
			return nil, err
		}
	}
	if run.ProviderAdmissionKey == "" {
		return raw, nil
	}
	version, err := json.Marshal(WorkerBindingContractVersion(run))
	if err != nil {
		return nil, err
	}
	fields["run_contract_version"] = version
	return json.Marshal(fields)
}

// Each complete envelope masks promoted MarshalJSON methods before encoding
// its plain fields. A marshaler on the embedded binding alone would otherwise
// swallow its parent's operation, payload and receipt fields.
func (p WorkerExecutionBinding) MarshalJSON() ([]byte, error) {
	type plain WorkerExecutionBinding
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerHoldWorkspaceRecoveryParams) MarshalJSON() ([]byte, error) {
	type plain WorkerHoldWorkspaceRecoveryParams
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p renewalTransientWire) MarshalJSON() ([]byte, error) {
	type plain renewalTransientWire
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerRunStateContext) MarshalJSON() ([]byte, error) {
	type plain WorkerRunStateContext
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerRunStateParams) MarshalJSON() ([]byte, error) {
	type plain WorkerRunStateParams
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerRunStateResult) MarshalJSON() ([]byte, error) {
	type plain WorkerRunStateResult
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerLeaseResult) MarshalJSON() ([]byte, error) {
	type plain WorkerLeaseResult
	version, host := ProcessRecoverySelection(p.ProcessDrainVersion, p.ProcessHost)
	return MarshalWorkerRunFrame(struct {
		plain
		ProcessDrainVersion *int                 `json:"process_drain_version,omitempty"`
		ProcessHost         *ProcessHostIdentity `json:"process_host,omitempty"`
		MarshalJSON         struct{}             `json:"-"`
	}{plain: plain(p), ProcessDrainVersion: version, ProcessHost: host})
}

func (p WorkerCompleteParams) MarshalJSON() ([]byte, error) {
	type plain WorkerCompleteParams
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerFailParams) MarshalJSON() ([]byte, error) {
	type plain WorkerFailParams
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}
func (p WorkerEscalateParams) MarshalJSON() ([]byte, error) {
	type plain WorkerEscalateParams
	return MarshalWorkerRunFrame(struct {
		plain
		MarshalJSON struct{} `json:"-"`
	}{plain: plain(p)})
}

// ProcessRecoverySelection omits the selection only for legacy worker frames.
func ProcessRecoverySelection(version int, host ProcessHostIdentity) (*int, *ProcessHostIdentity) {
	if version == 0 && host == (ProcessHostIdentity{}) {
		return nil, nil
	}
	return &version, &host
}

func (p WorkerLeaseParams) MarshalJSON() ([]byte, error) {
	type plain WorkerLeaseParams
	version, host := ProcessRecoverySelection(p.ProcessDrainVersion, p.ProcessHost)
	return json.Marshal(struct {
		plain
		ProcessDrainVersion *int                 `json:"process_drain_version,omitempty"`
		ProcessHost         *ProcessHostIdentity `json:"process_host,omitempty"`
	}{plain: plain(p), ProcessDrainVersion: version, ProcessHost: host})
}
