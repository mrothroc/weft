package pluginserver

import (
	"errors"
	"os"
	"strings"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/sqliteguard"
)

// The existing operator/scope probe is a complete fixture backend, not a local
// store composition. The partial backend below uses the actual owner gate.
func (p *maintenanceProbe) Preflight(string, public.MaintenanceRequest) error { return nil }

type partialMaintenanceProbe struct{ maintenanceProbe }

func (p *partialMaintenanceProbe) Preflight(method string, request public.MaintenanceRequest) error {
	port, ok := any(sqliteguard.NewOwner(nil, sqliteguard.Config{})).(interface {
		PreflightMaintenance(string, public.MaintenanceRequest) error
	})
	if !ok {
		return errors.New("public owner preflight missing")
	}
	return port.PreflightMaintenance(method, request)
}
func TestM0OwnerAbsentAndCloudRefusal(t *testing.T) {
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	for _, arm := range []string{"partial-owner", "cloud"} {
		t.Run(arm, func(t *testing.T) {
			request := maintenanceBridgeRequest(t)
			probe := &partialMaintenanceProbe{maintenanceProbe{target: request.Session.Target}}
			factory := func() (maintenanceTransportBackend, error) { return probe, nil }
			if arm == "cloud" {
				factory = nil
			}
			registry := NewRegistry()
			registerMaintenanceHandlers(registry, factory)
			raw, err := public.EncodeMaintenanceParams(public.MethodMaintenanceSessionState, request)
			if err != nil {
				t.Fatal(err)
			}
			_, err = registry.HandleRequest(t.Context(), "request", "daemon", public.MethodMaintenanceSessionState, raw)
			var refusal *transport.ProtocolError
			if !errors.As(err, &refusal) || refusal.Code != "METHOD_NOT_SUPPORTED" || probe.reads != 0 || probe.calls != 0 {
				t.Fatalf("partial/cloud refusal opened owner: %v reads=%d calls=%d", err, probe.reads, probe.calls)
			}
		})
	}
}

func TestMaintenanceBridgeAttributableCause(t *testing.T) {
	sentinel := errors.New("private provider sentinel /operator/path")
	original := &os.PathError{Op: "provider-preflight", Path: "/operator/path", Err: sentinel}
	request := maintenanceBridgeRequest(t)
	err := maintenanceBridgeError(public.MethodMaintenanceSnapshot, request, original)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "INTERNAL_ERROR" || refusal.Message != "maintenance_storage_unavailable" || err.Error() != refusal.Error() {
		t.Fatal("bridge cause changed public refusal", err)
	}
	var cause *os.PathError
	if !errors.Is(err, sentinel) || !errors.As(err, &cause) || cause.Path != "<redacted>" || !strings.HasPrefix(cause.Op, "maintenance/") {
		t.Fatal("bridge dropped attributable cause", err)
	}
}
