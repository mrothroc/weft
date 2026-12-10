package dispatch

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestNativeLegacyAcknowledgementReplayReadOnly(t *testing.T) {
	s, record, _, _ := atomicServiceFixture(t)
	if err := s.journalAtomicResolution(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	frozen := bytes.Clone(record.FrozenRequest)
	observer, err := sql.Open("sqlite", filepath.Join(s.deps.ProjectRoot, "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	observer.SetMaxOpenConns(1)
	t.Cleanup(func() {
		if err := observer.Close(); err != nil {
			t.Error(err)
		}
	})
	var before, after int
	if err = observer.QueryRow("PRAGMA data_version").Scan(&before); err != nil {
		t.Fatal(err)
	}
	s.deps.EscalationProvider = nil
	s.deps.DecisionSettlement = func(context.Context) (public.DispatchSettlementBackend, error) {
		t.Error("historical atomic acknowledgement requested new settlement authority")
		return nil, errors.New("authority unavailable")
	}
	if err = s.journalAtomicResolution(t.Context(), record); err != nil {
		t.Fatal("historical acknowledgement replay refused", err)
	}
	if err = observer.QueryRow("PRAGMA data_version").Scan(&after); err != nil || before != after || !bytes.Equal(record.FrozenRequest, frozen) {
		t.Fatalf("historical replay wrote or changed frozen evidence: versions %d/%d err=%v", before, after, err)
	}
}
