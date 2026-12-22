package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"unicode/utf8"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

const dispatcherIdentityKind = "dispatcher_identity"

var (
	ErrBindingOwnerLive     = errors.New("binding recovery refused: owning run is live")
	ErrBindingOwnerUnproven = errors.New("binding recovery refused: owning run liveness is unproven")
)

type dispatcherIdentity struct {
	Binding string                          `json:"binding_id"`
	PID     int                             `json:"pid,omitempty"`
	Birth   string                          `json:"birth,omitempty"`
	UID     int                             `json:"uid"`
	Host    daemonproto.ProcessHostIdentity `json:"host"`
}

func captureDispatcherIdentity(ctx context.Context, binding string) dispatcherIdentity {
	identity := dispatcherIdentity{Binding: binding, UID: os.Geteuid()}
	if !nativeOwnerIdentity() {
		return identity
	}
	host, err := procidentity.ProcessHostIdentity(ctx)
	if err != nil {
		return identity
	}
	process, err := procidentity.Probe(os.Getpid())
	if err != nil || process.StartedAt.IsZero() {
		return identity
	}
	identity.PID, identity.Birth, identity.Host = os.Getpid(), timefmt.Format(process.StartedAt.UTC()), host
	return identity
}

// nativeOwnerIdentity reports whether this host records and proves a run
// owner's native identity. Linux non-root hosts do neither, for current and
// legacy bindings alike.
func nativeOwnerIdentity() bool { return runtime.GOOS != "linux" || os.Geteuid() == 0 }

func bindingOperationID(authority, binding, purpose string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("weft:adhoc-binding:"+authority+":"+binding+":"+purpose)).String()
}

func (s *Store) insertDispatcherIdentity(ctx context.Context, q *sql.Conn, g Grant, identity dispatcherIdentity) error {
	if !utf8.ValidString(g.Run.RunID) || !utf8.ValidString(g.Run.Lease.Token) {
		return ErrConflict
	}
	op, err := NewOperation(dispatcherIdentityKind, identity)
	if err != nil {
		return err
	}
	op.ID = bindingOperationID(s.authorityID, identity.Binding, dispatcherIdentityKind)
	return s.insertConfirmedBindingOperation(ctx, q, g, op)
}

func (s *Store) insertConfirmedBindingOperation(ctx context.Context, q *sql.Conn, g Grant, op Operation) error {
	receipt, err := json.Marshal(s.Receipt(g, op))
	if err != nil {
		return err
	}
	now := timefmt.Format(s.now().UTC())
	_, err = q.ExecContext(ctx, `INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,receipt,created_at,confirmed_at)
VALUES(?,?,?,?,?,?,?,?,'confirmed',?,?,?)`, op.ID, g.Run.Lease.Token, g.Run.RunID, g.Run.Attempt, g.Run.Lease.Generation, op.Kind, op.Digest, []byte(op.Payload), receipt, now, now)
	return err
}

// checkBindingOwner proves the binding's dispatcher gone in the attempt's census.
// Only a binding that never recorded dispatcher identity takes the attested legacy
// proof; an unreadable or mismatched record stays unproven.
func (s *Store) checkBindingOwner(ctx context.Context, g Grant, binding string, req BindingRecoveryRequest, census recoveryCensus) (RecoveryObservation, error) {
	var identity dispatcherIdentity
	id := bindingOperationID(s.authorityID, binding, dispatcherIdentityKind)
	_, err := s.readConfirmedBindingOperation(ctx, g, id, dispatcherIdentityKind, &identity)
	if errors.Is(err, sql.ErrNoRows) {
		// Only a binding with no row at all under that operation ID is legacy;
		// an unconfirmed or differently kinded row stays unproven.
		var rows int
		if e := s.db.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_operations WHERE operation_id=?`, id).Scan(&rows); e != nil || rows != 0 {
			return RecoveryObservation{Proof: proofDispatcherIdentity, CensusHost: census.table.Host}, ErrBindingOwnerUnproven
		}
		return s.legacyOwnerProof(ctx, g, req, census)
	}
	obs := RecoveryObservation{Proof: proofDispatcherIdentity, CensusHost: census.table.Host}
	if err != nil || identity.Binding != binding || identity.PID <= 1 || identity.UID != os.Geteuid() {
		return obs, ErrBindingOwnerUnproven
	}
	if err := admitDispatcherAbsence(identity, census.table); err != nil {
		if errors.Is(err, ErrBindingOwnerLive) {
			return obs, fmt.Errorf("%w (PID %d). Wait for dispatch to finish and run weft workspace recovery-list again", err, identity.PID)
		}
		return obs, err
	}
	obs.dispatcher = identity
	return obs, nil
}

func admitDispatcherAbsence(identity dispatcherIdentity, table procidentity.IndependentTable) error {
	birth, err := timefmt.Parse(identity.Birth)
	if err != nil || birth.IsZero() || table.Host != identity.Host || table.OperatorUID != int64(identity.UID) ||
		!daemonproto.ValidLifecycleDigest(identity.Host.ScopeID) || !daemonproto.ValidLifecycleDigest(identity.Host.BootID) {
		return ErrBindingOwnerUnproven
	}
	for _, row := range table.Processes {
		if row.Process.PID != identity.PID {
			continue
		}
		observed, err := timefmt.Parse(row.Process.Birth)
		if err != nil || observed.IsZero() || row.ReadError != nil || row.UID != int64(identity.UID) {
			return ErrBindingOwnerUnproven
		}
		// Prefer a false refusal to treating clock drift or PID reuse as
		// absence. Only a missing PID in the complete original view clears.
		if (procidentity.Identity{StartedAt: birth}).Matches(procidentity.Identity{StartedAt: observed}) {
			return ErrBindingOwnerLive
		}
		return ErrBindingOwnerUnproven
	}
	return nil
}

func (s *Store) readConfirmedBindingOperation(ctx context.Context, g Grant, id, kind string, dst any) (Receipt, error) {
	op := Operation{ID: id, Kind: kind}
	if err := s.db.QueryRowContext(ctx, `SELECT request_digest,payload FROM adhoc_operations WHERE operation_id=? AND kind=?`, id, kind).Scan(&op.Digest, &op.Payload); err != nil {
		return Receipt{}, err
	}
	receipt, err := s.ReadReceipt(ctx, g, op)
	if err != nil {
		return Receipt{}, err
	}
	return receipt, decodeBindingOperation(op, dst)
}

func decodeBindingOperation(op Operation, dst any) error {
	if err := op.validate(); err != nil {
		return err
	}
	var body operationPayload
	if err := daemonproto.DecodeClosed(op.Payload, &body); err != nil {
		return err
	}
	return daemonproto.DecodeClosed(body.Value, dst)
}
