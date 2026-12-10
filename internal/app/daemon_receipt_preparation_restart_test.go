package app

import (
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestReceiptPreparationColdProviderReplay(t *testing.T) {
	for _, boundary := range []string{"reserve", "release", "open"} {
		t.Run(boundary, func(t *testing.T) {
			root := characterizationAppIsolation(t)
			p, s := journalAppProvider(t, root)
			b := receiptBackend(p)
			contract, err := b.Contract(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			params := receiptReserveParams(root, contract.ProviderNamespace, "cold-preparation")
			grant, err := b.Reserve(t.Context(), params)
			if err != nil {
				t.Fatal(err)
			}
			var opened receiptCandidate
			release := daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: grant.PreparationID, SessionID: grant.SessionID, OwnershipToken: grant.OwnershipToken, ExpectedProviderNamespace: grant.ProviderNamespace}
			if boundary == "release" {
				if _, err = b.Release(t.Context(), release); err != nil {
					t.Fatal(err)
				}
			}
			if boundary == "open" {
				// Reuse the common candidate builder on a separate permitted root, leaving
				// the first reservation unpublished. Both must survive a cold provider.
				opened = newReceiptCandidate(t, p, t.TempDir(), "cold-open")
			}
			var path string
			if err = s.DB().QueryRow("SELECT file FROM pragma_database_list WHERE name='main'").Scan(&path); err != nil {
				t.Fatal(err)
			}
			if err = p.transport.Close(); err != nil {
				t.Fatal(err)
			}
			cold := receiptBackend(journalAppProviderAt(t, root, path))
			replay, err := cold.Reserve(t.Context(), params)
			if err != nil {
				t.Fatal(err)
			}
			want := grant
			if boundary == "release" {
				want.State = "released"
			}
			if replay != want {
				t.Fatal("cold reserve replay rotated ownership or revived a tombstone")
			}
			if boundary == "release" {
				if _, err = cold.Release(t.Context(), release); err != nil {
					t.Fatal(err)
				}
				receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions WHERE status='active'", 0)
			} else {
				receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions WHERE id=? AND status='active'", 1, grant.SessionID)
			}
			count := 1
			if boundary == "open" {
				count = 2
				replayOpen, e := cold.Open(t.Context(), opened.open)
				if e != nil || replayOpen.Handle != opened.handle {
					t.Fatal("cold exact open replay rotated current handle")
				}
				receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_lifecycle_handles", 1)
			}
			receiptCount(t, s.DB(), "SELECT count(*) FROM dispatch_session_reservations", count)
			receiptCount(t, s.DB(), "SELECT count(*) FROM work_sessions", count)
		})
	}
}
