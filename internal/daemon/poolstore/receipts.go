package poolstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"unicode/utf8"
	"wefthq.dev/weft/internal/daemon/escalation"

	"wefthq.dev/weft/core/executor"

	"wefthq.dev/weft/core/timefmt"
)

const envelopeVersion = 1

type operation struct {
	rowKey string
	kind   string
	key    string
	digest string
}

func newOperation(rowKey, kind, key string, req any) (operation, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return operation{}, err
	}
	digest := sha256.Sum256(data)
	return operation{rowKey: rowKey, kind: kind, key: key, digest: hex.EncodeToString(digest[:])}, nil
}

func loadReceipt[T any](ctx context.Context, conn *sql.Conn, op operation) (T, bool, error) {
	var receipt T
	var digest string
	var version int
	var raw []byte
	err := conn.QueryRowContext(ctx, `SELECT request_digest,envelope_version,receipt FROM pool_operations
		WHERE run_row=? AND kind=? AND op_key=?`, op.rowKey, op.kind, op.key).Scan(&digest, &version, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, false, nil
	}
	if err != nil {
		return receipt, false, err
	}
	if digest != op.digest {
		return receipt, false, fmt.Errorf("%w: %s operation input changed", ErrConflict, op.kind)
	}
	if version != envelopeVersion || raw == nil {
		return receipt, false, fmt.Errorf("%w: %s receipt is unsupported or unsettled", ErrUnavailable, op.kind)
	}
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return receipt, false, fmt.Errorf("%w: decode %s receipt: %v", ErrUnavailable, op.kind, err)
	}
	return receipt, true, nil
}

func (op operation) settle(ctx context.Context, conn *sql.Conn, generation int64, at string, receipt any) error {
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `INSERT INTO pool_operations
		(run_row,kind,op_key,generation,request_digest,envelope_version,receipt,created_at,settled_at)
		VALUES (?,?,?,?,?,?,?,?,?)`, op.rowKey, op.kind, op.key, generation, op.digest, envelopeVersion, raw, at, at)
	return err
}

type CompleteRequest struct {
	GrantIdentity
	OperationKey string
	Status       string
	Result       []byte
}

type Receipt struct {
	GrantIdentity
	Status     string
	TerminalAt string
	Result     []byte
}

func (s *Store) Complete(ctx context.Context, req CompleteRequest) (Receipt, error) {
	if !req.valid() || !validText(req.OperationKey) {
		return Receipt{}, fmt.Errorf("%w: complete requires full grant identity and operation key", ErrInvalid)
	}
	var receipt Receipt
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		at := timefmt.Format(s.now())
		rowKey, status, err := leaseRun(ctx, conn, req.RunID)
		if err != nil {
			return err
		}
		if err := requireLegacyRun(ctx, conn, rowKey); err != nil {
			return err
		}
		op, err := newOperation(rowKey, "complete", req.OperationKey, req)
		if err != nil {
			return err
		}
		replay, found, err := loadReceipt[Receipt](ctx, conn, op)
		if err != nil {
			return err
		}
		if found {
			// The terminal receipt stays recoverable after its grant is retired.
			receipt = replay
			return nil
		}
		switch req.Status {
		case "completed", "failed", "cancelled":
		default:
			return fmt.Errorf("%w: complete requires completed, failed, or cancelled status", ErrInvalid)
		}
		if err := requireLiveGrant(ctx, conn, req.GrantIdentity, at); err != nil {
			return err
		}
		if status != "leased" {
			return ErrStaleGrant
		}
		if _, err := conn.ExecContext(ctx, `UPDATE pool_runs SET status=?,terminal_at=? WHERE row_key=?`,
			req.Status, at, rowKey); err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE pool_grants SET retired_at=? WHERE run_id=? AND generation=?`,
			at, req.RunID, req.Generation); err != nil {
			return err
		}
		receipt = Receipt{GrantIdentity: req.GrantIdentity, Status: req.Status, TerminalAt: at, Result: req.Result}
		return op.settle(ctx, conn, req.Generation, at, receipt)
	})
	if err != nil {
		return Receipt{}, err
	}
	return receipt, nil
}

type TerminalKind string

const (
	TerminalComplete        TerminalKind = "complete"
	TerminalFail            TerminalKind = "fail"
	TerminalEscalate        TerminalKind = "escalate"
	TerminalSchedulerCancel TerminalKind = "scheduler-cancel"
)

type TerminalRequest struct {
	ExecutionRef
	Kind         TerminalKind
	OperationKey string
	Result       []byte
	ResultRef    *executor.WorkspaceResultRef
	EscalationID string
	Drain        *executor.DrainEvidence
}

type PendingCancellation struct {
	AdmissionRef
	ExpectedGeneration int64
	OperationKey       string
}

type TerminalReceipt struct {
	RowKey       string
	Generation   int64
	Kind         TerminalKind
	Status       string
	TerminalAt   string
	Result       []byte
	ResultRef    *executor.WorkspaceResultRef
	EscalationID string
	CapacityHeld bool
}

func (kind TerminalKind) status() string {
	switch kind {
	case TerminalComplete:
		return "completed"
	case TerminalFail, TerminalEscalate:
		return "failed"
	case TerminalSchedulerCancel:
		return "cancelled"
	}
	return ""
}

func (s *Store) SettleTerminal(ctx context.Context, req TerminalRequest) (TerminalReceipt, error) {
	status := req.Kind.status()
	if status == "" || !validText(req.OperationKey) || (req.Kind == TerminalEscalate) != validText(req.EscalationID) ||
		(req.Kind != TerminalEscalate && req.EscalationID != "") ||
		(req.Drain != nil && req.Drain.State != "unknown" && !drainProven(*req.Drain)) {
		return TerminalReceipt{}, ErrInvalid
	}
	var receipt TerminalReceipt
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		var err error
		receipt, err = s.settleTerminalOn(ctx, conn, req, false)
		return err
	})
	if err != nil {
		return TerminalReceipt{}, err
	}
	return receipt, nil
}

func (s *Store) settleTerminalOn(ctx context.Context, conn *sql.Conn, req TerminalRequest, admitted bool) (TerminalReceipt, error) {
	var receipt TerminalReceipt
	status := req.Kind.status()
	offer, err := s.resolveExecution(ctx, conn, req.ExecutionRef)
	if err != nil {
		return receipt, err
	}
	req.Binding = req.Binding.Canonical()
	op, err := grantOperation(offer, "terminal", req)
	if err != nil {
		return receipt, err
	}
	replay, found, err := loadReceipt[TerminalReceipt](ctx, conn, op)
	if err != nil {
		return receipt, err
	}
	if found {
		return replay, nil
	}
	at := timefmt.Format(s.now())
	current, entered, err := grantEntry(ctx, conn, offer)
	if err != nil {
		return receipt, err
	}
	if !current || offer.Run.Status != "leased" {
		return receipt, ErrStaleGrant
	}
	if !admitted && req.Kind != TerminalSchedulerCancel {
		if err := requireLiveGrant(ctx, conn, offer.Grant.GrantIdentity, at); err != nil {
			return receipt, err
		}
	}
	if err := requireNoPendingEffect(ctx, conn, offer.Run.RowKey); err != nil {
		return receipt, err
	}
	if req.Drain != nil && req.Drain.State == "proven_drained" &&
		req.Drain.Reason == executor.DrainReasonNoEngineLaunch && len(req.Drain.Evidence) == 0 {
		if err := verifyNoProcessLaunch(ctx, conn, offer); err != nil {
			return receipt, err
		}
	}
	held := (req.Drain != nil && !drainProven(*req.Drain)) ||
		(req.Kind != TerminalComplete && entered && req.Drain == nil)
	receipt = TerminalReceipt{
		RowKey: offer.Run.RowKey, Generation: offer.Grant.Generation, Kind: req.Kind,
		Status: status, TerminalAt: at, Result: req.Result, ResultRef: req.ResultRef,
		EscalationID: req.EscalationID, CapacityHeld: held,
	}
	if err := writeTerminal(ctx, conn, op, receipt); err != nil {
		return receipt, err
	}
	if held {
		hold, err := grantOperation(offer, "terminal-hold", req.Drain)
		if err != nil {
			return receipt, err
		}
		if err := hold.settle(ctx, conn, offer.Grant.Generation, at, req.Drain); err != nil {
			return receipt, err
		}
		if err := insertProcessHold(ctx, conn, offer, req.Drain, at); err != nil {
			return receipt, err
		}
	}
	// Preserve a held capacity slot while excluding further grant effects.
	offer.Run.Status = status
	return receipt, expireExecution(ctx, conn, offer, at, !held)
}

func (s *Store) CancelPending(ctx context.Context, req PendingCancellation) (TerminalReceipt, error) {
	if !req.valid() || !validText(req.OperationKey) || req.ExpectedGeneration < 0 {
		return TerminalReceipt{}, ErrInvalid
	}
	var receipt TerminalReceipt
	err := s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		run, err := readRun(ctx, conn, "row_key", req.RowKey)
		if err != nil {
			return err
		}
		if req.AdmissionRef != run.AdmissionRef() {
			return ErrConflict
		}
		op, err := newOperation(run.RowKey, "terminal", strconv.FormatInt(req.ExpectedGeneration, 10), req)
		if err != nil {
			return err
		}
		replay, found, err := loadReceipt[TerminalReceipt](ctx, conn, op)
		if err != nil {
			return err
		}
		if found {
			receipt = replay
			return nil
		}
		var generation int64
		var current bool
		err = conn.QueryRowContext(ctx, `SELECT COALESCE(MAX(generation),0),COALESCE(MAX(retired_at IS NULL),0)
			FROM pool_grants WHERE run_id=?`, run.RunID).Scan(&generation, &current)
		if err != nil {
			return err
		}
		if (run.Status != "pending" && run.Status != "provisional") || current || generation != req.ExpectedGeneration {
			return ErrConflict
		}
		if err := requireNoPendingEffect(ctx, conn, run.RowKey); err != nil {
			return err
		}
		receipt = TerminalReceipt{
			RowKey: run.RowKey, Generation: generation, Kind: TerminalSchedulerCancel,
			Status: "cancelled", TerminalAt: timefmt.Format(s.now()),
		}
		return writeTerminal(ctx, conn, op, receipt)
	})
	if err != nil {
		return TerminalReceipt{}, err
	}
	return receipt, nil
}

func writeTerminal(ctx context.Context, conn *sql.Conn, op operation, receipt TerminalReceipt) error {
	result, err := conn.ExecContext(ctx, `UPDATE pool_runs SET status=?,terminal_at=?
		WHERE row_key=? AND status IN ('pending','leased')`, receipt.Status, receipt.TerminalAt, receipt.RowKey)
	if err := requireChanged(result, err, ErrConflict); err != nil {
		return err
	}
	return op.settle(ctx, conn, receipt.Generation, receipt.TerminalAt, receipt)
}

func (s *Store) InspectTerminal(ctx context.Context, rowKey string, generation int64) (TerminalReceipt, error) {
	var raw []byte
	var version int
	err := s.db.QueryRowContext(ctx, `SELECT receipt,envelope_version FROM pool_operations
		WHERE run_row=? AND generation=? AND kind='terminal' AND op_key=?`,
		rowKey, generation, strconv.FormatInt(generation, 10)).Scan(&raw, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return TerminalReceipt{}, ErrNotFound
	}
	if err != nil {
		return TerminalReceipt{}, err
	}
	var receipt TerminalReceipt
	if version != envelopeVersion || json.Unmarshal(raw, &receipt) != nil {
		return TerminalReceipt{}, ErrUnavailable
	}
	return receipt, nil
}

// RecordProgress acknowledges a diagnostic only under live, exact authority.
func (s *Store) RecordProgress(ctx context.Context, ref ExecutionRef, progress int, message string) error {
	if progress < 0 || progress > 100 || !utf8.ValidString(message) {
		return ErrInvalid
	}
	return s.immediate(ctx, func(ctx context.Context, conn *sql.Conn) error {
		offer, err := s.resolveExecution(ctx, conn, ref)
		if err != nil {
			return err
		}
		at := timefmt.Format(s.now())
		if err := requireLiveGrant(ctx, conn, offer.Grant.GrantIdentity, at); err != nil {
			return err
		}
		report := struct {
			Generation int64
			Percent    int
			Message    string
		}{offer.Grant.Generation, progress, message}
		op, err := newOperation(offer.Run.RowKey, "progress", "", report)
		if err != nil {
			return err
		}
		// The TaskSource interface carries no event ID. Identical diagnostic
		// reports for one generation share a receipt.
		op.key = op.digest
		if _, found, err := loadReceipt[json.RawMessage](ctx, conn, op); err != nil || found {
			return err
		}
		return op.settle(ctx, conn, offer.Grant.Generation, at, report)
	})
}

// EscalationForPause resolves the inbox identity generated by the daemon store.
func (s *Store) EscalationForPause(ctx context.Context, task, pause string) (string, error) {
	if task == "" || pause == "" {
		return "", ErrUnavailable
	}
	ctx, cancel := escalation.WithInboxBudget(ctx)
	defer cancel()
	inbox, err := escalation.OpenInbox(ctx, filepath.Join(s.root, ".weft", "daemon.db"), false)
	if err != nil {
		return "", err
	}
	defer func() { _ = inbox.Close() }()
	// A concurrent answer can precede terminal settlement. Look at history,
	// rejecting a second occurrence even when it names a different task.
	rows, err := inbox.ListAllEscalations(ctx)
	if err != nil {
		return "", err
	}
	var id string
	for _, row := range rows {
		if row.Metadata["weft_local_pause_id"] != pause {
			continue
		}
		if id != "" || row.ID == "" || row.TaskID != task {
			return "", ErrUnavailable
		}
		id = row.ID
	}
	if id == "" {
		return "", ErrUnavailable
	}
	return id, nil
}
