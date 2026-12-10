package admissionstore

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

func observationFixture(t *testing.T) (*Store, Record, PlacementTerminalObservation) {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := candidate()
	c.Placement = "edge"
	c.FrozenRequest = []byte(`{"ProviderID":"provider","Contract":{"dedup_namespace_id":"ledger"}}`)
	r, _, err := s.Resolve(t.Context(), c, func() string { return "observed-run" })
	if err != nil {
		t.Fatal(err)
	}
	a := journalBegin(t, s, r, "ledger")
	accepted, err := json.Marshal(daemonproto.EnqueueResult{RunAdmission: a.Run, AdmissionKey: r.ProviderAdmissionKey, Status: "accepted", DedupNamespaceID: "ledger"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.FinishNamedAcceptance(t.Context(), r, a.Token, accepted); err != nil {
		t.Fatal(err)
	}
	if err = s.FinishNamedWorkspace(t.Context(), r, &daemonproto.WorkspaceUploadReceipt{WorkspaceUploadResult: daemonproto.WorkspaceUploadResult{ArtifactURI: "archive/1", SHA256: strings.Repeat("a", 64)}}, false); err != nil {
		t.Fatal(err)
	}
	obs := PlacementTerminalObservation{
		RunID: r.Run.RunID, Kind: executor.TerminalReportComplete, Attempt: 1, EventID: "settled-event", Sequence: 9,
		ReceiptDigest: strings.Repeat("a", 64), ProviderID: "provider", DedupNamespaceID: "ledger",
		ReportedResult: executor.ProviderResultExplicitEmpty, ObservedAt: time.Now(),
	}
	return s, r, obs
}

func TestPlacementObservationWriteOnce(t *testing.T) {
	s, r, obs := observationFixture(t)
	if _, found, err := s.ReadPlacementTerminalObservation(t.Context(), r); err != nil || found {
		t.Fatalf("expected no initial observation: found=%t err=%v", found, err)
	}
	got, err := s.RecordPlacementTerminalObservation(t.Context(), r, obs)
	if err != nil || got.RunID != obs.RunID || got.ReportedResult != obs.ReportedResult ||
		got.ObservedAt.Location() != time.UTC || timefmt.Format(got.ObservedAt) != timefmt.Format(obs.ObservedAt) {
		t.Fatalf("observation was not inserted: %+v, %v", got, err)
	}
	obs.ObservedAt = obs.ObservedAt.Add(time.Minute)
	again, err := s.RecordPlacementTerminalObservation(t.Context(), r, obs)
	if err != nil || got != again {
		t.Fatalf("idempotent re-record did not return original: %+v, %v", again, err)
	}
	obs.ReceiptDigest = strings.Repeat("b", 64)
	if _, err := s.RecordPlacementTerminalObservation(t.Context(), r, obs); !errors.Is(err, ErrObservationConflict) {
		t.Fatalf("different receipt digest was not refused as a typed conflict: %v", err)
	}
	retained, found, err := New(s.path).ReadPlacementTerminalObservation(t.Context(), r)
	if err != nil || !found || retained != got {
		t.Fatalf("conflict changed original: %+v, found=%t, %v", retained, found, err)
	}
}

func TestPlacementObservationChecksFrozenIdentity(t *testing.T) {
	s, r, obs := observationFixture(t)
	t.Run("provider", func(t *testing.T) {
		bad := obs
		bad.ProviderID = "replacement"
		stale := r
		stale.FrozenRequest = []byte(`{"ProviderID":"replacement","Contract":{"dedup_namespace_id":"ledger"}}`)
		if _, err := s.RecordPlacementTerminalObservation(t.Context(), stale, bad); err == nil {
			t.Fatal("replacement provider was accepted using caller-supplied snapshot")
		}
	})
	t.Run("namespace", func(t *testing.T) {
		bad := obs
		bad.DedupNamespaceID = "replacement-ledger"
		if _, err := s.RecordPlacementTerminalObservation(t.Context(), r, bad); err == nil {
			t.Fatal("replacement namespace was accepted")
		}
	})
	if _, found, err := s.ReadPlacementTerminalObservation(t.Context(), r); err != nil || found {
		t.Fatalf("identity refusal recorded an observation: found=%t, %v", found, err)
	}
}

func TestPlacementObservationUpgradesProviderSchemaTwo(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var version string
	if err := db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='provider_schema_version'").Scan(&version); err != nil || version != "2" {
		t.Fatalf("fixture requires provider schema 2: %q, %v", version, err)
	}
	if _, err := db.Exec("DROP TABLE IF EXISTS dispatch_placement_terminal_observations"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DELETE FROM _dispatch_admission_meta WHERE key='placement_observation_schema_version'"); err != nil {
		t.Fatal(err)
	}
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM dispatch_placement_terminal_observations").Scan(&count); err != nil || count != 0 {
		t.Fatalf("upgrade did not install empty observation table: count=%d, %v", count, err)
	}
}

func TestPlacementObservationMaintenance(t *testing.T) {
	s, r, obs := observationFixture(t)
	if _, err := s.RecordPlacementTerminalObservation(t.Context(), r, obs); err != nil {
		t.Fatal(err)
	}
	raw, err := s.ExportForMaintenance(t.Context())
	if err != nil || !strings.Contains(string(raw), `"name":"dispatch_placement_terminal_observations"`) || !strings.Contains(string(raw), obs.EventID) {
		t.Errorf("maintenance export omitted observation: %v", err)
	}
	inventory, err := s.CaptureMaintenanceInventory(t.Context(), "admission")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range inventory.records {
		if row.format == "placement-terminal-observation-row-v1" && strings.Contains(string(row.original), obs.EventID) {
			return
		}
	}
	t.Fatal("maintenance inventory omitted observation row")
}
