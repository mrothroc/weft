package app

import (
	"context"
	"encoding/json"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/mcp"
)

// Routing fixtures submit explicit admission facts; no invalid request is repaired.
func appAdmissionRequest() mcp.EnqueueRequest {
	return mcp.EnqueueRequest{
		AdmissionKey: "routing-admission", TaskID: "routing-task", RequiredEngine: "engine",
		Run:      coreexecutor.RunAdmission{RunID: "routing-run", Placement: "pool", DispatchedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)},
		Contract: daemonproto.EnqueueContract{ExecutionTimeout: "1m"},
	}
}

func appAdmissionAcknowledgment(params json.RawMessage) (hostproto.EnqueueResult, error) {
	envelope, err := hostproto.DecodeEnqueueParams(params)
	if err != nil {
		return hostproto.EnqueueResult{}, err
	}
	var request mcp.EnqueueRequest
	if err := json.Unmarshal(envelope.Request, &request); err != nil {
		return hostproto.EnqueueResult{}, err
	}
	return hostproto.EnqueueResult{RunContractVersion: hostproto.RunContractVersion, Status: "accepted", AdmissionKey: request.AdmissionKey, RunAdmission: request.Run, DedupNamespaceID: envelope.ExpectedDedupNamespaceID}, nil
}

func appLifecycleContract(namespace string) map[string]any {
	return map[string]any{
		"version": 2, "contract": daemonproto.DispatchLifecycleContract, "provider_namespace": namespace,
		"acceptance": "atomic-enqueue-v1", "session_ownership": "exclusive-reservation-v1", "retention": "authority-lifetime",
		"methods": daemonproto.DispatchLifecycleMethods(), "guarded_dispatch_modes": []string{daemonproto.DispatchModePoll, daemonproto.DispatchModePush},
	}
}

// Simulate a push-capable daemon while retaining the real SQLite receipt and
// enqueue implementation behind it.
func invokePushFixture(ctx context.Context, provider *journalProtocolProvider, method string, raw json.RawMessage) (json.RawMessage, error) {
	result, err := provider.HandleComponentRequest(ctx, "daemon", method, raw)
	if err != nil || method != daemonproto.MethodDispatchLifecycleContract {
		return result, err
	}
	contract, err := daemonproto.DecodeDispatchLifecycleContractResult(result)
	if err != nil {
		return nil, err
	}
	return json.Marshal(appLifecycleContract(contract.ProviderNamespace))
}
