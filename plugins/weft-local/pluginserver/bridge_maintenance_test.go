package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

type maintenanceProbe struct {
	target       public.MaintenanceTarget
	reads, calls int
}

func (p *maintenanceProbe) Target(context.Context) (public.MaintenanceTarget, error) {
	p.reads++
	return p.target, nil
}
func (p *maintenanceProbe) Call(_ context.Context, _ string, q public.MaintenanceRequest, principal string) (public.MaintenanceResult, error) {
	p.calls++
	ref := q.Session
	ref.PrincipalID = principal
	return public.MaintenanceResult{Version: 1, Session: ref, Phase: "available", Sources: []public.MaintenanceSource{}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: q.Payload}, nil
}
func maintenanceBridgeRequest(t *testing.T) public.MaintenanceRequest {
	t.Helper()
	d := strings.Repeat("a", 64)
	return public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "owner", StoreID: "namespace", Root: t.TempDir()}, Plan: public.MaintenancePlanRef{PlanID: "plan", ManifestDigest: d, Digest: d}, SessionID: "session", Epoch: "0"}, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Limit: 1, Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Digest: public.MaintenanceBytesDigest(nil), Data: []byte{}}}
}
func TestMaintenanceBridgeOperatorAndScope(t *testing.T) {
	for _, arm := range []string{"operator", "worker-credential", "foreign-owner", "claimed-principal", "unsupported"} {
		t.Run(arm, func(t *testing.T) {
			t.Setenv("WEFT_WORKER_CREDENTIAL", "")
			q := maintenanceBridgeRequest(t)
			backend := &maintenanceProbe{target: q.Session.Target}
			factory := func() (maintenanceTransportBackend, error) { return backend, nil }
			switch arm {
			case "worker-credential":
				t.Setenv("WEFT_WORKER_CREDENTIAL", "worker")
			case "foreign-owner":
				q.Session.Target.OwnerID = "other"
			case "claimed-principal":
				q.Session.PrincipalID = "foreign-principal"
			case "unsupported":
				factory = func() (maintenanceTransportBackend, error) { return nil, nil }
			}
			registry := NewRegistry()
			registerMaintenanceHandlers(registry, factory)
			if !registry.hasMethods("daemon", public.MaintenanceMethods()) {
				t.Fatal("incomplete administrative registration")
			}
			raw, e := public.EncodeMaintenanceParams(public.MethodMaintenanceSessionState, q)
			if e != nil {
				t.Fatal(e)
			}
			result, e := registry.HandleRequest(t.Context(), "request", "daemon", public.MethodMaintenanceSessionState, raw)
			if arm == "operator" {
				if e != nil {
					t.Fatal(e)
				}
				reply, e := public.DecodeMaintenanceResponse(public.MethodMaintenanceSessionState, q, result)
				if e != nil {
					t.Fatal(e)
				}
				if reply.Session.PrincipalID != fmt.Sprintf("uid:%d", os.Geteuid()) || backend.calls != 1 {
					t.Fatal("existing OS principal not bound", reply, backend.calls)
				}
			} else {
				var protocol *transport.ProtocolError
				if !errors.As(e, &protocol) || backend.calls != 0 {
					t.Fatal("refusal did not precede effects", e, backend.calls)
				}
				details, e := json.Marshal(protocol.Details)
				if e != nil {
					t.Fatal(e)
				}
				if _, e = public.DecodeMaintenanceErrorDetails(protocol.Code, details); e != nil {
					t.Fatal("untyped administrative refusal", e)
				}
				if arm == "worker-credential" && backend.reads != 0 {
					t.Fatal("unauthorized request reached owner read")
				}
			}
		})
	}
}

func TestMaintenanceBridgeRealFraming(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	q := maintenanceBridgeRequest(t)
	backend := &maintenanceProbe{target: q.Session.Target}
	registry := NewRegistry()
	registerMaintenanceHandlers(registry, func() (maintenanceTransportBackend, error) { return backend, nil })
	params, e := public.EncodeMaintenanceParams(public.MethodMaintenanceSessionState, q)
	if e != nil {
		t.Fatal(e)
	}
	var input bytes.Buffer
	if e = transport.NewWriter(&input).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: public.MethodMaintenanceSessionState, RequestID: "request", Params: params}); e != nil {
		t.Fatal(e)
	}
	frame, e := transport.NewReader(&input).ReadFrame()
	if e != nil {
		t.Fatal(e)
	}
	var request transport.Request
	if e = jsonstrict.Decode(frame, &request); e != nil {
		t.Fatal(e)
	}
	result, e := registry.HandleRequest(t.Context(), request.RequestID, request.Component, request.Method, request.Params)
	if e != nil {
		t.Fatal(e)
	}
	var output bytes.Buffer
	if e = transport.NewWriter(&output).WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID, Result: result}); e != nil {
		t.Fatal(e)
	}
	frame, e = transport.NewReader(&output).ReadFrame()
	if e != nil {
		t.Fatal(e)
	}
	var response transport.Response
	if e = jsonstrict.Decode(frame, &response); e != nil {
		t.Fatal(e)
	}
	if response.RequestID != request.RequestID {
		t.Fatal("lost framing correlation")
	}
	if _, e = public.DecodeMaintenanceResponse(request.Method, q, response.Result); e != nil {
		t.Fatal(e)
	}
}
