package sqlite

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// Pool artifact receipts reuse the historical adhoc_task_receipts table as an
// opaque receipt container. The pool namespace (binding and operation
// prefixes, kind pool_artifact) is disjoint from ad hoc receipts, needs no
// guard row, and grants no authority: a fresh effect still requires the
// acquisition's lease mutation.
const poolArtifactKind = "pool_artifact"

// PoolArtifactReceipt is the exact committed outcome of one pool artifact
// operation: an acknowledgment or a typed definitive refusal.
type PoolArtifactReceipt struct {
	Version int                   `json:"version"`
	Ack     *executor.ArtifactAck `json:"ack,omitempty"`
	Refusal string                `json:"refusal,omitempty"`
}

// PoolArtifactKey identifies an operation within one registered acquisition.
type PoolArtifactKey struct {
	Worker    string
	Store     string
	Execution string
	Run       executor.RunBinding
	Operation string
	Request   string // digest of the exact sealed request and its negotiated options
}

func (k PoolArtifactKey) binding() string {
	return "pool:" + executor.ArtifactDigest([]string{k.Worker, k.Store, k.Execution, k.Run.RunID, k.Run.Lease.Token, k.Run.Lease.Generation})
}

func (k PoolArtifactKey) operation() string { return "pool-artifact:" + k.Operation }

// ErrPoolArtifactConflict is a same-key request whose sealed input differs.
var ErrPoolArtifactConflict = errors.New("pool artifact operation key reused with different input")

// ReadPoolArtifactReceipt returns the exact committed receipt, sql.ErrNoRows
// when none exists, or ErrPoolArtifactConflict for a changed input.
func ReadPoolArtifactReceipt(ctx context.Context, store storage.Store, k PoolArtifactKey) (PoolArtifactReceipt, error) {
	var receipt PoolArtifactReceipt
	read := func(tx storage.Store) error {
		q, err := completionSQL(tx)
		if err != nil {
			return err
		}
		var raw []byte
		var digest string
		err = q.QueryRowContext(ctx, `SELECT receipt,request_digest FROM adhoc_task_receipts WHERE operation_id=? AND binding_id=? AND run_id=? AND attempt=? AND lease_generation=? AND kind=?`, k.operation(), k.binding(), k.Run.RunID, k.Run.Attempt, k.Run.Lease.Generation, poolArtifactKind).Scan(&raw, &digest)
		if err != nil {
			return err
		}
		if digest != k.Request {
			return ErrPoolArtifactConflict
		}
		if err = json.Unmarshal(raw, &receipt); err != nil || receipt.Version != 1 || (receipt.Ack == nil) == (receipt.Refusal == "") {
			return errors.Join(model.ErrInvalid, err)
		}
		return nil
	}
	if _, inside := store.(*txStore); inside {
		return receipt, read(store)
	}
	return receipt, ownTxOn(ctx, store, read)
}

// PutPoolArtifactReceipt records the receipt in the caller's transaction, the
// same one that commits the hook's effects.
func PutPoolArtifactReceipt(ctx context.Context, store storage.Store, k PoolArtifactKey, task string, receipt PoolArtifactReceipt) error {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	q, err := completionSQL(store)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO adhoc_task_receipts(operation_id,binding_id,task_id,run_id,attempt,lease_generation,kind,request_digest,receipt,committed_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, k.operation(), k.binding(), task, k.Run.RunID, k.Run.Attempt, k.Run.Lease.Generation, poolArtifactKind, k.Request, raw, timefmt.Format(time.Now().UTC()))
	return err
}
