package sqliteguard

import (
	"context"
	"errors"
	"testing"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestM0CoverageAndCensusPublicPreflight(t *testing.T) {
	_, _, p := maintenanceSessionFixture(t)
	p.Payload.Format = "native-maintenance-m0-plan-v2"
	config := completePreflightConfig(t)
	config.Coverage = &CoverageDeclaration{OwnerID: p.Session.Target.OwnerID, Revision: "coverage-v1", Required: []string{"source-prepare", "writer"}, Guarded: []string{"source-prepare", "writer"}}
	reads := 0
	config.Quiescence = func(method string, request public.MaintenanceRequest) error {
		reads++
		return public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", method, request.OperationID, request.Session.SessionID)
	}
	owner := NewOwner(nil, config)
	err := owner.PreflightMaintenance(public.MethodMaintenanceSessionBegin, p)
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "CONFLICT" || reads != 1 {
		t.Fatal("public preflight skipped census", reads, err)
	}
	config.Coverage.Guarded = config.Coverage.Guarded[:1]
	reads = 0
	owner = NewOwner(nil, config)
	requireUnsupportedPreflight(t, owner.PreflightMaintenance(public.MethodMaintenanceSessionBegin, p))
	if reads != 0 {
		t.Fatal("partial coverage consulted runtime before pure refusal")
	}
	config.Coverage.Guarded = append(config.Coverage.Guarded, "writer")
	config.Quiescence = nil
	owner = NewOwner(nil, config)
	_, err = owner.BeginMaintenanceSession(context.Background(), Plan{}, p)
	requireUnsupportedPreflight(t, err)
}
func TestM0CoverageRejectsUnregisteredCreator(t *testing.T) {
	_, _, p := maintenanceSessionFixture(t)
	d := CoverageDeclaration{OwnerID: p.Session.Target.OwnerID, Revision: "coverage-v1", Required: []string{"writer", "added-creator"}, Guarded: []string{"writer"}}
	requireUnsupportedPreflight(t, d.Preflight(public.MethodMaintenanceSessionBegin, p))
	d.Guarded = append(d.Guarded, "added-creator")
	if err := d.Preflight(public.MethodMaintenanceSessionBegin, p); err != nil {
		t.Fatal("complete native declaration refused", err)
	}
	d.Guarded = append(d.Guarded, "unregistered")
	requireUnsupportedPreflight(t, d.Preflight(public.MethodMaintenanceSessionBegin, p))
}
