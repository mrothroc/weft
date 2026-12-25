package adhoclease

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/storepaths"
)

var (
	ErrBindingNotFound         = errors.New("binding not found in this source scope")
	ErrBindingRecoveryConflict = errors.New("binding recovery conflict: refresh weft workspace recovery-list")
	ErrBindingDrainUnproven    = errors.New("binding recovery refused: execution drain is unproven")
	ErrBindingRemoteUnproven   = errors.New("binding recovery refused: remote effect outcome is unproven")
	ErrBindingReleaseRefused   = errors.New("binding recovery refused: provider guard release was refused")
)

type BindingRecoveryRequest struct {
	AcceptUnprovenDrain bool   `json:"accept_unproven_drain,omitempty"`
	ExpectedRevision    uint64 `json:"expected_revision,omitempty"`
	BindingID           string `json:"binding_id"`
	Source              string `json:"source_root"`
	ExpectedRecord      string `json:"expected_record"`
	Reason              string `json:"reason"`
	AllowUnknown        string `json:"allow_unknown,omitempty"`
	// LegacyHostAttestation is the operator's audited statement that this is the
	// machine and PID namespace that ran a binding recorded without dispatcher
	// identity. It is part of the audit intent and so of its digest.
	LegacyHostAttestation string `json:"legacy_host_attestation,omitempty"`
}

func (r BindingRecoveryRequest) Validate() error {
	if r.AcceptUnprovenDrain != (r.ExpectedRevision != 0) || r.AcceptUnprovenDrain && (r.AllowUnknown != "" || r.LegacyHostAttestation != "") {
		return errors.New("--accept-unproven-drain requires a positive --expected-revision and cannot be combined with overrides")
	}
	id, err := uuid.Parse(r.BindingID)
	digest, digestErr := hex.DecodeString(r.ExpectedRecord)
	if err != nil || id.String() != r.BindingID || digestErr != nil || len(digest) != 32 ||
		hex.EncodeToString(digest) != r.ExpectedRecord || !validRecoveryReason(r.Reason) ||
		r.AllowUnknown != "" && !validRecoveryReason(r.AllowUnknown) ||
		r.LegacyHostAttestation != "" && !validRecoveryReason(r.LegacyHostAttestation) {
		return errors.New("recover-binding requires a full binding ID, --expected-record and nonblank audit reasons")
	}
	return nil
}

func validRecoveryReason(reason string) bool {
	return strings.TrimSpace(reason) != "" && len(reason) <= executor.FailureMessageLimit && utf8.ValidString(reason) && !strings.ContainsRune(reason, 0)
}

type bindingRecoveryIntent struct {
	BindingOnly []interruptedLaunch `json:"binding_only_drains,omitempty"`
	Waived      []string            `json:"waived_drains,omitempty"`
	BindingRecoveryRequest
	Action     string   `json:"action"`
	Actor      string   `json:"actor"`
	Epoch      string   `json:"issuer_epoch"`
	Generation string   `json:"generation"`
	Revision   uint64   `json:"binding_revision"`
	Unresolved []string `json:"unresolved_operation_ids"`
}

type BindingRecoveryResult struct {
	TaskRef     string  `json:"-"` // For host advice, never part of the receipt.
	BindingID   string  `json:"binding_id"`
	RunID       string  `json:"run_id"`
	IssuerEpoch string  `json:"issuer_epoch"`
	State       string  `json:"state"`
	GuardAbsent bool    `json:"guard_absent"`
	Receipt     Receipt `json:"receipt"`
	Settlement  string  `json:"settlement,omitempty"`
	Replayed    bool    `json:"replayed"`
	NextPolicy  string  `json:"next_task_policy_step,omitempty"`
}

// BindingRecovery carries only settlement authority for one admitted audit.
type BindingRecovery struct {
	store        *Store
	grant        Grant
	binding      TaskBinding
	epoch, keyID string
	audit        Operation
	observation  Operation
	intent       bindingRecoveryIntent
	request      BindingRecoveryRequest
}

func (a *EffectAttachment) BindingRecoveryOperationID(id string) string {
	return bindingOperationID(a.store.authorityID, id, bindingRecoveryAction)
}

func (s *Store) bindingAudit(ctx context.Context, q rowReader, row bindingRecoverySnapshot) (op Operation, intent bindingRecoveryIntent, state string, err error) {
	op.ID = bindingOperationID(s.authorityID, row.ID, bindingRecoveryAction)
	err = q.QueryRowContext(ctx, `SELECT kind,request_digest,payload,state FROM adhoc_operations WHERE operation_id=? AND lease_token=?`, op.ID, row.Token).Scan(&op.Kind, &op.Digest, &op.Payload, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return op, intent, "", nil
	}
	if err == nil {
		err = decodeBindingOperation(op, &intent)
	}
	if err == nil && (op.Kind != "reconcile" || intent.Action != bindingRecoveryAction || intent.BindingID != row.ID ||
		intent.Source != row.Source || intent.Epoch != row.Epoch || intent.Generation != row.Generation) {
		err = ErrBindingRecoveryConflict
	}
	return op, intent, state, err
}

func (a *EffectAttachment) BeginBindingRecovery(ctx context.Context, req BindingRecoveryRequest) (recovery *BindingRecovery, replay *BindingRecoveryResult, err error) {
	if err := req.Validate(); err != nil {
		return nil, nil, err
	}
	if !filepath.IsAbs(req.Source) || filepath.Join(req.Source, storepaths.DirName, storepaths.DaemonDBFileName) != a.Locator() {
		return nil, nil, ErrBindingRecoveryConflict
	}
	s := a.store
	first, err := s.bindingSnapshot(ctx, s.db, req.BindingID, req.Source)
	if err != nil {
		return nil, nil, err
	}
	err = s.withGate(ctx, first.Run, false, func() error {
		row, err := s.bindingSnapshot(ctx, s.db, req.BindingID, req.Source)
		if err != nil {
			return err
		}
		g, err := historicalGrant(ctx, s.db, row.Token)
		if err != nil {
			return err
		}
		audit, intent, state, err := s.bindingAudit(ctx, s.db, row)
		if err != nil {
			return err
		}
		actor := "uid:" + strconv.Itoa(os.Geteuid())
		if state != "" {
			if intent.Actor != actor || intent.Reason != req.Reason || !s.matchesBindingRecoveryRequest(ctx, g, row, audit, intent, req) {
				return ErrBindingRecoveryConflict
			}
			if state == "confirmed" {
				receipt, err := s.ReadReceipt(ctx, g, audit)
				if err != nil {
					return err
				}
				settlement, err := bindingSettlement(ctx, s.db, row.ID, row.Token)
				if err != nil {
					return err
				}
				result := bindingResult(row, receipt, true, settlement)
				replay = &result
				return nil
			}
			if state != "uncertain" {
				return ErrBindingRecoveryConflict
			}
		} else if row.Digest != req.ExpectedRecord || row.Phase == "closed" && row.GuardAbsent {
			return ErrBindingRecoveryConflict
		}
		if req.AcceptUnprovenDrain {
			if !GrantReleased(row.GrantState) {
				return ErrBindingOwnerUnproven
			}
			if !row.GuardAbsent && row.Revision != req.ExpectedRevision || state == "" && len(row.Unresolved) != 0 {
				return ErrBindingRecoveryConflict
			}
			if _, err := s.reserveVersion(ctx, row.ID, row.Token); err != nil {
				return err
			}
		}
		if row.Newer || !GrantReleased(row.GrantState) && row.CurrentGeneration != row.Generation {
			return ErrBindingRecoveryConflict
		}
		obs, err := s.proveBindingSettleable(ctx, g, row.ID, req, intent.Waived)
		if err != nil {
			return err
		}
		if state == "" {
			intent = bindingRecoveryIntent{BindingOnly: obs.BindingOnly, Waived: obs.Waived, BindingRecoveryRequest: req, Action: bindingRecoveryAction, Actor: actor, Epoch: row.Epoch, Generation: row.Generation, Revision: row.Revision, Unresolved: row.Unresolved}
			audit, err = NewOperation("reconcile", intent)
			if err != nil {
				return err
			}
			audit.ID = a.BindingRecoveryOperationID(row.ID)
			if err := s.startBindingAudit(ctx, g, row, audit); err != nil {
				return err
			}
		}
		if !slices.Equal(obs.BindingOnly, intent.BindingOnly) {
			return ErrBindingRecoveryConflict
		}
		var observation Operation
		if len(obs.BindingOnly) > 0 || obs.Proof == proofLegacyAttested || len(obs.Recovered) != 0 || len(obs.Waived) != 0 {
			if err := s.write(ctx, func(q *sql.Conn) error {
				var e error
				observation, e = s.recordRecoveryObservation(ctx, q, g, row.ID, audit.ID, obs)
				return e
			}); err != nil {
				return err
			}
		}
		recovery = &BindingRecovery{store: s, grant: g, binding: TaskBinding{ID: row.ID, ReservationID: row.ReservationID, PluginOwner: row.Owner, StoreID: row.StoreID, ActorID: row.Actor},
			epoch: row.Epoch, keyID: row.KeyID, observation: observation, audit: audit, intent: intent, request: req}
		return nil
	})
	return recovery, replay, err
}

func (s *Store) startBindingAudit(ctx context.Context, g Grant, target bindingRecoverySnapshot, op Operation) error {
	return s.write(ctx, func(q *sql.Conn) error {
		row, err := s.bindingSnapshot(ctx, q, target.ID, target.Source)
		if err != nil {
			return err
		}
		if row.Digest != target.Digest {
			return ErrBindingRecoveryConflict
		}
		if _, err := q.ExecContext(ctx, `INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,created_at)
VALUES(?,?,?,?,?,?,?,?,'pending',?)`, op.ID, g.Run.Lease.Token, g.Run.RunID, g.Run.Attempt, g.Run.Lease.Generation, op.Kind, op.Digest, []byte(op.Payload), timefmt.Format(s.now().UTC())); err != nil {
			return err
		}
		if err := claimOperation(ctx, q, op.ID); err != nil {
			return err
		}
		return s.revokeGrant(ctx, q, g)
	})
}

func bindingResult(row bindingRecoverySnapshot, receipt Receipt, replayed bool, settlement string) BindingRecoveryResult {
	task := "'" + strings.ReplaceAll(row.Task, "'", "'\"'\"'") + "'"
	return BindingRecoveryResult{TaskRef: row.Task, BindingID: row.ID, RunID: row.Run, IssuerEpoch: row.Epoch, State: "confirmed",
		GuardAbsent: true, Receipt: receipt, Replayed: replayed, Settlement: settlement,
		NextPolicy: "The run's hold is clear. In the original checkout, check `weft tasks get --task-id " + task + "`. If a claim remains, release it with `weft tasks release --task-id " + task + " --agent-id YOUR_ID --reason \"<why>\"` now that the run is settled. If that release is refused, an operator with live tenant_admin can run `weft tasks release --task-id " + task + " --agent-id YOUR_ID --override-by <operator> --override-reason \"<why>\"`."}
}

func (r *BindingRecovery) AuditState(ctx context.Context) string {
	if err := verifyOperation(ctx, r.store.db, r.grant, r.audit); err != nil {
		return "unknown"
	}
	var state string
	if err := r.store.db.QueryRowContext(ctx, `SELECT state FROM adhoc_operations WHERE operation_id=?`, r.audit.ID).Scan(&state); err != nil {
		return "unknown"
	}
	return state
}

func (r *BindingRecovery) Finish(ctx context.Context) (result BindingRecoveryResult, err error) {
	s, g := r.store, r.grant
	err = s.withGate(ctx, g.Run.RunID, false, func() error {
		return s.write(ctx, func(q *sql.Conn) error {
			row, err := s.bindingSnapshot(ctx, q, r.binding.ID, g.SourceRoot)
			if err != nil {
				return err
			}
			if row.Token != g.Run.Lease.Token || row.Phase != "closed" || !row.GuardAbsent || !GrantReleased(row.GrantState) {
				return ErrBindingRemoteUnproven
			}
			if len(row.Unresolved) > 1 || len(row.Unresolved) == 1 && row.Unresolved[0] != r.audit.ID {
				return ErrBindingRemoteUnproven
			}
			if err := verifyOperation(ctx, q, g, r.audit); err != nil {
				return err
			}
			receipt := s.Receipt(g, r.audit)
			raw, err := json.Marshal(receipt)
			if err != nil {
				return err
			}
			update, err := q.ExecContext(ctx, `UPDATE adhoc_operations SET state='confirmed',receipt=?,confirmed_at=?
WHERE operation_id=? AND state='uncertain'`, raw, timefmt.Format(s.now().UTC()), r.audit.ID)
			if err != nil {
				return err
			}
			n, err := update.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				var exact bool
				if err := q.QueryRowContext(ctx, `SELECT state='confirmed' AND receipt=? FROM adhoc_operations WHERE operation_id=?`, raw, r.audit.ID).Scan(&exact); err != nil || !exact {
					return ErrBindingRecoveryConflict
				}
			}
			settlement, err := bindingSettlement(ctx, q, row.ID, row.Token)
			if err != nil {
				return err
			}
			result = bindingResult(row, receipt, n == 0, settlement)
			return nil
		})
	})
	return result, err
}
