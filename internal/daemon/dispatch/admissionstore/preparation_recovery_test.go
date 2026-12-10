package admissionstore

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestPreparationRecoveryFindsOriginalIntentAndConditionalRelease(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	port, ok := any(s).(interface {
		UnfinishedPreparations(context.Context, string, string, string, string, string) ([]daemonproto.SchedulerDispatchPreparation, error)
		PreparationRelease(context.Context, string) (daemonproto.WorkSessionReleaseParams, string, error)
	})
	if !ok {
		t.Fatal("missing preparation recovery reader")
	}
	request := prepRequest(t, "original")
	var p daemonproto.WorkSessionReserveParams
	if err := json.Unmarshal(request, &p); err != nil {
		t.Fatal(err)
	}
	if err := s.PrepareSession(t.Context(), "scope", "enqueue", "key", digest([]byte("input")), request, time.Now()); err != nil {
		t.Fatal(err)
	}
	found, err := port.UnfinishedPreparations(t.Context(), "scope", "enqueue", "new-key", p.Begin.TaskID, p.Begin.RepoRoot)
	if err != nil || len(found) != 1 || found[0].PreparationID != p.PreparationID || found[0].ExpectedProviderNamespace != p.ExpectedProviderNamespace {
		t.Fatalf("lost original reserve identity: %v %v", found, err)
	}
	if err = s.RecordReservation(t.Context(), p.PreparationID, prepGrant(t, p.PreparationID), time.Now()); err != nil {
		t.Fatal(err)
	}
	release, phase, err := port.PreparationRelease(t.Context(), p.PreparationID)
	if err != nil || phase != "reserved" || release.OwnershipToken != "private-owner-canary" || release.SessionID != "reserved-session" {
		t.Fatal("missing conditional release control")
	}
	if err = s.RequestPreparationRelease(t.Context(), p.PreparationID, time.Now()); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(daemonproto.WorkSessionReleaseResult{Version: 1, PreparationID: p.PreparationID, SessionID: release.SessionID, ProviderNamespace: release.ExpectedProviderNamespace, State: "released"})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecordPreparationRelease(t.Context(), p.PreparationID, raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	found, err = port.UnfinishedPreparations(t.Context(), "scope", "enqueue", "key", p.Begin.TaskID, p.Begin.RepoRoot)
	if err != nil || len(found) != 0 {
		t.Fatal("released intent was recovered again")
	}
}
