package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

type publicMaintenancePreflight interface {
	PreflightMaintenance(string, public.MaintenanceRequest) error
	BeginMaintenanceSession(context.Context, Plan, public.MaintenanceRequest) (*Session, error)
	BeginReservedMaintenanceSession(context.Context, *Reservation, Plan, public.MaintenanceRequest) (*Session, error)
}

func completePreflightConfig(t *testing.T) Config {
	t.Helper()
	c := Config{SourcePath: filepath.Join(t.TempDir(), "absent.db"), Control: "control", Receipts: "receipts",
		Verify:         func(context.Context, *sql.Conn, Plan) error { return nil },
		CurrentSources: func(context.Context, *sql.Conn, Plan) ([]public.MaintenanceSource, error) { return nil, nil },
		Stage:          func(context.Context, *sql.Conn, State, public.MaintenanceRequest) error { return nil },
		Operate: func(context.Context, *sql.Conn, State, string, public.MaintenanceRequest, []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
			return public.MaintenanceResult{}, nil
		},
	}
	c.Preflight = func(method string, p public.MaintenanceRequest) error {
		if p.Payload.Format != "native-maintenance-m0-plan-v2" {
			return public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_version_unsupported", method, p.OperationID, p.Session.SessionID)
		}
		return nil
	}
	return c
}
func requireUnsupportedPreflight(t *testing.T, err error) {
	t.Helper()
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "METHOD_NOT_SUPPORTED" {
		t.Fatalf("partial profile accepted or wrong refusal: %v", err)
	}
}
func TestM0AllOwnersPreflightBeforeBegin(t *testing.T) {
	port, ok := any(NewOwner(nil, Config{})).(publicMaintenancePreflight)
	if !ok {
		t.Fatal("public complete-profile preflight path missing")
	}
	_, plan, request := maintenanceSessionFixture(t)
	request.Payload.Format = "native-maintenance-m0-plan-v2"
	for _, missing := range []string{"SourcePath", "Control", "Receipts", "Verify", "CurrentSources", "Stage", "Operate", "Preflight"} {
		t.Run(missing, func(t *testing.T) {
			config := completePreflightConfig(t)
			field := reflect.ValueOf(&config).Elem().FieldByName(missing)
			field.SetZero()
			port = any(NewOwner(nil, config)).(publicMaintenancePreflight)
			requireUnsupportedPreflight(t, port.PreflightMaintenance(public.MethodMaintenanceSessionBegin, request))
			// nil database and reservation prove rejection precedes any writer/open.
			_, err := port.BeginMaintenanceSession(t.Context(), plan, request)
			requireUnsupportedPreflight(t, err)
			_, err = port.BeginReservedMaintenanceSession(t.Context(), nil, plan, request)
			requireUnsupportedPreflight(t, err)
		})
	}
}
func TestM0PreflightCompleteAndOldProfiles(t *testing.T) {
	_, _, p := maintenanceSessionFixture(t)
	port, ok := any(NewOwner(nil, completePreflightConfig(t))).(publicMaintenancePreflight)
	if !ok {
		t.Fatal("public complete-profile preflight path missing")
	}
	requireUnsupportedPreflight(t, port.PreflightMaintenance(public.MethodMaintenanceSessionBegin, p))
	p.Payload.Format = "native-maintenance-m0-plan-v2"
	if err := port.PreflightMaintenance(public.MethodMaintenanceSessionBegin, p); err != nil {
		t.Fatal(err)
	}
}
