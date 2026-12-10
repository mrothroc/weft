package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestLifecycleContractRealStdioStorageAvailable(t *testing.T) {
	h := newDispatchMCPTestHarness(t)
	response := h.Call(daemonproto.MethodDispatchLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: 1})
	if response.Error != nil {
		t.Fatalf("implemented receipt storage refused support: %v", response.Error)
	}
	if _, err := daemonproto.DecodeDispatchLifecycleContractResult(response.Result); err != nil {
		t.Fatal(err)
	}
	var advertised struct {
		Version int      `json:"version"`
		Modes   []string `json:"guarded_dispatch_modes"`
	}
	if err := json.Unmarshal(response.Result, &advertised); err != nil || advertised.Version != 2 || !slices.Equal(advertised.Modes, []string{daemonproto.DispatchModePoll}) {
		t.Fatalf("bundled provider did not advertise v2 poll: %s, %v", response.Result, err)
	}
	response = h.Call(daemonproto.MethodDispatchLifecycleContract, json.RawMessage(`{"version":1,"Version":1}`))
	if response.Error == nil || response.Error.Code != daemonproto.CodeInvalidParams {
		t.Fatal("real stdio contract handler lost original strictness")
	}
}

// Remove with "Remove v1 dispatch-lifecycle result acceptance once the external provider serves v2".
func TestGuardedDispatchV1RealStdio(t *testing.T) {
	provider := receiptprovider.New(receiptprovider.Hooks{})
	h := startDaemonStdioSession(t, func(registry *pluginserver.Registry, _ *weftlocal.Plugin) ([]string, error) {
		for _, method := range append([]string{hostproto.MethodRunContract, hostproto.MethodEnqueue}, daemonproto.DispatchLifecycleMethods()...) {
			registry.Register(hostproto.ComponentDaemon, method, func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
				return provider.Invoke(ctx, method, raw)
			})
		}
		registry.Register(hostproto.ComponentDaemon, daemonproto.MethodDispatchLifecycleContract, func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
			if string(raw) != `{"version":1}` {
				return nil, daemonproto.LifecycleInvalid("unexpected probe version")
			}
			return json.Marshal(map[string]any{
				"version": 1, "contract": daemonproto.DispatchLifecycleContract, "provider_namespace": provider.Namespace,
				"acceptance": "atomic-enqueue-v1", "session_ownership": "exclusive-reservation-v1", "retention": "authority-lifetime",
				"methods": daemonproto.DispatchLifecycleMethods(),
			})
		})
		return []string{hostproto.ComponentDaemon}, nil
	})
	var calls []string
	q := mcp.NewProtocolEnqueuer(func(_ context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		calls = append(calls, method)
		response := h.Call(method, raw)
		return hostproto.DecodeDaemonResponse(method, &response)
	}, nil).WithProviderName(func() string { return "rollout-provider" })
	service := dispatch.NewService(dispatch.Deps{ProjectRoot: h.root, Enqueuer: q, ProcessResolver: fixtureresolver.New(t)})
	input := dispatch.EnqueueInput{TaskID: "task", Prompt: "payload", Workflow: "simple-pipeline", Executor: "engine", Target: "cloud"}
	_, err := service.PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if slices.Contains(calls, daemonproto.MethodWorkSessionReserve) || slices.Contains(calls, hostproto.MethodEnqueue) || !slices.Contains(calls, daemonproto.MethodDispatchLifecycleContract) {
		t.Errorf("v1 push reached effects or skipped negotiation: %v", calls)
	}
	if d := dispatch.DiagnoseAdmissionPolicy(err); d == nil || d.ErrorKind != daemonproto.ErrorKindDispatchModeUnsupported || d.Details["submission_outcome"] != "not_submitted" || !strings.Contains(d.Message, "has not advertised guarded dispatch modes") {
		t.Fatalf("missing v1 push refusal: %v", err)
	}
}

func TestLifecycleOldProviderRealStdioRefusesBeforePreparation(t *testing.T) {
	t.Parallel()
	registry := pluginserver.NewRegistry()
	registry.Register(hostproto.ComponentDaemon, hostproto.MethodRunContract, func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(hostproto.RunContractResult{Version: 1, PoolAdmission: true, RunBinding: true, PoolAdmissionDedup: hostproto.PoolAdmissionDedupContract, DedupNamespaceID: "old-provider-namespace"})
	})
	effects := 0
	for _, method := range []string{hostproto.MethodEnqueue, daemonproto.MethodWorkSessionBegin} {
		registry.Register(hostproto.ComponentDaemon, method, func(context.Context, json.RawMessage) (json.RawMessage, error) {
			effects++
			return json.RawMessage(`{}`), nil
		})
	}
	hostIn, providerOut := io.Pipe()
	providerIn, hostOut := io.Pipe()
	server := pluginserver.NewServer("old-provider", "1", []string{hostproto.ComponentDaemon}, registry)
	finished := make(chan error, 1)
	go func() { finished <- server.Serve(context.Background(), providerIn, providerOut) }()
	writer, reader := transport.NewWriter(hostOut), transport.NewReader(hostIn)
	t.Cleanup(func() {
		_ = writer.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown})
		_ = hostOut.Close()
		_ = providerIn.Close()
		_ = providerOut.Close()
		_ = hostIn.Close()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Error("old provider did not stop")
		}
	})
	if err := writer.WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion, Capabilities: transport.DefaultHostCapabilities()}); err != nil {
		t.Fatal(err)
	}
	if _, err := reader.ReadFrame(); err != nil {
		t.Fatal(err)
	}
	calls := 0
	invoke := func(_ context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
		calls++
		if err := writer.WriteFrame(transport.Request{Type: transport.TypeRequest, Component: hostproto.ComponentDaemon, Method: method, Params: params, RequestID: strconv.Itoa(calls)}); err != nil {
			return nil, err
		}
		raw, err := reader.ReadFrame()
		if err != nil {
			return nil, err
		}
		var response transport.Response
		if err = json.Unmarshal(raw, &response); err != nil {
			return nil, err
		}
		return hostproto.DecodeDaemonResponse(method, &response)
	}
	mints := 0
	service := dispatch.NewService(dispatch.Deps{ProjectRoot: t.TempDir(), Enqueuer: mcp.NewProtocolEnqueuer(invoke, nil).WithProviderName(func() string { return "old-provider" }), MintRunID: func() string { mints++; return "run" }})
	_, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Prompt: "payload", Executor: "engine"}, dispatch.ConfigSnapshot{})
	var unavailable *dispatch.ProviderLifecycleUnavailableError
	var protocol *transport.ProtocolError
	if !errors.As(err, &unavailable) || unavailable.Provider != "old-provider" || !errors.As(err, &protocol) || protocol.ErrorKind() != daemonproto.ErrorKindMethodNotFound || calls != 3 || effects != 0 || mints != 0 {
		t.Fatal("old provider bypassed negotiated before-write refusal")
	}
}
