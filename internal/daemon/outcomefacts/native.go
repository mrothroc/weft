package outcomefacts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// NativeSelectionAuthority is host-owned ad hoc authority captured by trusted
// composition. It must serialize the callback with revoke/expiry in daemon.db.
// Pool authority cannot use this seam or a callback that checks another store.
type NativeSelectionAuthority interface {
	WithOutsideDecisionSelection(context.Context, executor.RunEvent, daemonproto.OutsideDecisionSource, func(*sql.Conn, string, time.Time) error) error
}
type nativeEvidence struct {
	AuthorityID  string                            `json:"authority_id"`
	Source       daemonproto.OutsideDecisionSource `json:"source"`
	EventDigest  string                            `json:"event_digest"`
	AuthorizedAt time.Time                         `json:"authorized_at"`
}

// SelectNative durably stages the candidate, then inserts selected evidence in
// the host authority's transaction. It is never wired automatically. Reconciliation
// of already committed evidence is a private historical read, not a new effect.
func (s *Store) SelectNative(ctx context.Context, c Candidate, authority NativeSelectionAuthority) (executor.EventReceipt, error) {
	if authority == nil {
		return executor.EventReceipt{}, errors.New("native outside decision authority required")
	}
	_, source, err := validateCandidate(c)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	if source.Kind != "adhoc" {
		return executor.EventReceipt{}, errors.New("native selection is ad hoc only")
	}
	if err = s.Stage(ctx, c); err != nil {
		return executor.EventReceipt{}, err
	}
	digest, err := daemonproto.OutsideDecisionEventDigest(c.Event)
	if err != nil {
		return executor.EventReceipt{}, err
	}
	err = authority.WithOutsideDecisionSelection(ctx, c.Event, source, func(conn *sql.Conn, id string, at time.Time) error {
		// Reject an accidentally composed foreign database rather than writing core
		// facts beside a different authority. Locators are private, never on the wire.
		var seq int
		var name, path string
		if err := conn.QueryRowContext(ctx, "PRAGMA database_list").Scan(&seq, &name, &path); err != nil {
			return err
		}
		expected, err := filepath.EvalSymlinks(s.path)
		if err != nil {
			return err
		}
		actual, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		if expected != actual || id == "" || at.IsZero() {
			return errors.New("outside decision native store binding refused")
		}
		evidence := nativeEvidence{AuthorityID: id, Source: source, EventDigest: digest, AuthorizedAt: at}
		var prior []byte
		err = conn.QueryRowContext(ctx, "SELECT evidence_json FROM outside_decision_facts WHERE event_id=?", c.Event.EventID).Scan(&prior)
		if err == nil {
			var old nativeEvidence
			if json.Unmarshal(prior, &old) != nil || old.AuthorityID != id || old.EventDigest != digest || !sameNativeSource(old.Source, source) || old.AuthorizedAt.IsZero() {
				return ErrConflict
			}
			evidence = old // Exact retry retains the first authorization time/provenance.
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		return insertFact(ctx, conn, c.Event, evidence)
	})
	if err != nil {
		return executor.EventReceipt{}, err
	}
	return factReceipt(c.Event)
}

func sameNativeSource(a, b daemonproto.OutsideDecisionSource) bool { return reflect.DeepEqual(a, b) }
