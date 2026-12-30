package adhoclease

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/storepaths"
)

const discardInspectionAction = "discard_inspection_workspace"

type WorkspaceDiscardRequest struct {
	Source      string `json:"source_root"`
	WorkspaceID string `json:"workspace_id"`
	Digest      string `json:"record_digest"`
	Reason      string `json:"reason"`
}

func (r WorkspaceDiscardRequest) Validate() error {
	id, idErr := hex.DecodeString(r.WorkspaceID)
	digest, digestErr := hex.DecodeString(r.Digest)
	if idErr != nil || len(id) != 16 || hex.EncodeToString(id) != r.WorkspaceID ||
		digestErr != nil || len(digest) != 32 || hex.EncodeToString(digest) != r.Digest ||
		strings.TrimSpace(r.Reason) == "" || len(r.Reason) > executor.FailureMessageLimit || !utf8.ValidString(r.Reason) {
		return errors.New("discard requires a full workspace ID, --expected-record digest and nonblank --reason")
	}
	return nil
}

type discardInspectionIntent struct {
	WorkspaceDiscardRequest
	Action         string               `json:"action"`
	Actor          string               `json:"actor"`
	Root           string               `json:"workspace_root"`
	Branch         string               `json:"branch"`
	TerminalID     string               `json:"terminal_operation_id"`
	TerminalKind   string               `json:"terminal_kind"`
	BindingAuditID string               `json:"binding_recovery_operation_id,omitempty"`
	Drain          discardDrainEvidence `json:"drain"`
	Empty          *emptyUnsettledProof `json:"empty_unsettled,omitempty"`
	Evidence       *discardEvidence     `json:"evidence,omitempty"`
}

type emptyUnsettledProof struct {
	Base   string `json:"base_commit"`
	Joined int    `json:"joined"`
}

type discardEvidence struct {
	SHA256 string `json:"sha256"`
}

type WorkspaceDiscardEvidenceLocation struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type WorkspaceDiscardResult struct {
	WorkspaceID    string                            `json:"workspace_id"`
	Discarded      bool                              `json:"discarded"`
	Branch         string                            `json:"branch"`
	BranchRetained bool                              `json:"branch_retained"`
	Receipt        Receipt                           `json:"receipt"`
	Replayed       bool                              `json:"replayed"`
	Evidence       *WorkspaceDiscardEvidenceLocation `json:"evidence,omitempty"`
}

type WorkspaceDiscardIncomplete struct {
	OperationID string
	State       string
	Err         error
}

func (e *WorkspaceDiscardIncomplete) Error() string {
	return "discard operation " + e.OperationID + " is " + e.State
}
func (e *WorkspaceDiscardIncomplete) Unwrap() error { return e.Err }

func (a *EffectAttachment) WorkspaceDiscardOperationID(workspaceID string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("weft:discard-inspection:"+a.store.authorityID+":"+workspaceID)).String()
}

// DiscardInspectionWorkspace accepts one exact audit intent under the original
// ad hoc authority. A committed receipt only permits metadata finalization.
func (a *EffectAttachment) DiscardInspectionWorkspace(ctx context.Context, req WorkspaceDiscardRequest) (WorkspaceDiscardResult, error) {
	var zero WorkspaceDiscardResult
	if err := req.Validate(); err != nil {
		return zero, err
	}
	if os.Geteuid() < 0 || !filepath.IsAbs(req.Source) || filepath.Join(req.Source, storepaths.DirName, storepaths.DaemonDBFileName) != a.Locator() {
		return zero, ErrConflict
	}
	actor := "uid:" + strconv.Itoa(os.Geteuid())
	id := a.WorkspaceDiscardOperationID(req.WorkspaceID)
	s := a.store
	base := s.layout.Workspaces()
	g, op, intent, state, err := s.readInspectionDiscard(ctx, id, req, actor)
	if err != nil {
		return zero, err
	}
	switch state {
	case "uncertain":
		return zero, &WorkspaceDiscardIncomplete{OperationID: id, State: "uncertain"}
	case "confirmed":
		return s.finishInspectionDiscard(ctx, base, g, op, intent, true)
	case "", "pending":
	default:
		return zero, ErrConflict
	}

	record, err := findInspectionDiscardRecord(ctx, base, req)
	if err != nil {
		return zero, err
	}
	g, err = historicalGrant(ctx, s.db, record.LeaseToken)
	if err != nil {
		return zero, err
	}
	if !inspectionDiscardGrantMatches(g, record) {
		return zero, ErrConflict
	}

	var resultRef *executor.WorkspaceResultRef
	var dirtyResult bool
	priorEvidence := intent.Evidence
	intent = discardInspectionIntent{WorkspaceDiscardRequest: req, Action: discardInspectionAction, Actor: actor, Root: record.RootDir, Branch: record.Branch}
	err = s.withGate(ctx, g.Run.RunID, false, func() error {
		ref, dirty, err := s.inspectDiscardTarget(ctx, g, Operation{ID: id}, record, &intent)
		if err != nil {
			return err
		}
		resultRef = ref
		dirtyResult = dirty
		if !dirty {
			return nil
		}
		return sourceFilesystemEffect(ctx, s.db, func() error {
			if priorEvidence != nil {
				intent.Evidence = priorEvidence
				return nil
			}
			var err error
			intent.Evidence, err = s.captureDiscardEvidence(ctx, id, record, *resultRef)
			return err
		})
	})
	if err != nil {
		return zero, err
	}
	op, err = NewOperation("reconcile", intent)
	if err != nil {
		return zero, err
	}
	op.ID = id
	if err := s.RecordIntent(ctx, g, op, Recovery); err != nil {
		return zero, err
	}
	err = s.WithGrantEffect(ctx, g, op, Recovery, func() error {
		if intent.Empty != nil || dirtyResult || intent.BindingAuditID != "" {
			if dirtyResult && intent.Evidence == nil {
				return &WorkspaceEvidenceIncomplete{Root: record.RootDir, Err: errors.New("no evidence archive was recorded")}
			}
			var current discardInspectionIntent
			ref, dirty, err := s.inspectDiscardTarget(ctx, g, op, record, &current)
			if err != nil {
				return err
			}
			if (current.Empty != nil) != (intent.Empty != nil) || (intent.Empty != nil && *current.Empty != *intent.Empty) ||
				current.TerminalKind != intent.TerminalKind || current.TerminalID != intent.TerminalID ||
				dirty != dirtyResult || current.BindingAuditID != intent.BindingAuditID ||
				current.Drain != intent.Drain || *ref != *resultRef {
				return ErrConflict
			}
		} else if err := s.inspectionDiscardReady(ctx, g, op); err != nil {
			return err
		}
		return sourceFilesystemEffect(ctx, s.db, func() error {
			if _, err := privateDirectory(filepath.Dir(record.RootDir)); err != nil {
				return err
			}
			var removeErr error
			if intent.Empty != nil {
				removeErr = executor.RemoveEmptyManagedWorktreeTree(ctx, base, record, resultRef, g.Run.Attempt)
			} else {
				removeErr = s.removeInspectionDiscardTree(ctx, base, op.ID, record, resultRef, intent.Evidence)
			}
			if removeErr != nil {
				return removeErr
			}
			if _, err := os.Lstat(record.RootDir); !os.IsNotExist(err) {
				return errors.New("managed worktree absence could not be verified")
			}
			return nil
		})
	})
	if err != nil {
		_, _, _, state, readErr := s.readInspectionDiscard(ctx, id, req, actor)
		if readErr == nil && state == "confirmed" {
			return s.finishInspectionDiscard(ctx, base, g, op, intent, true)
		}
		if readErr != nil || state == "uncertain" {
			return zero, &WorkspaceDiscardIncomplete{OperationID: id, State: "uncertain", Err: errors.Join(err, readErr)}
		}
		return zero, err
	}
	if err := s.Confirm(ctx, g, op, s.Receipt(g, op)); err != nil {
		return zero, &WorkspaceDiscardIncomplete{OperationID: id, State: "uncertain", Err: err}
	}
	return s.finishInspectionDiscard(ctx, base, g, op, intent, false)
}

// InspectWorkspaceDiscard evaluates the same recovery-discard preflight that
// DiscardInspectionWorkspace runs before it records an intent. It writes
// nothing: no intent, no evidence, no filesystem effect and no row change. The
// returned error is a *WorkspaceDiscardRefusal when a classified rule refuses.
func (a *EffectAttachment) InspectWorkspaceDiscard(ctx context.Context, record executor.WorktreeRecord) error {
	_, err := a.InspectEmptyDiscard(ctx, record)
	return err
}

// InspectEmptyDiscard returns whether a successful discard preflight used
// the empty unsettled route. Other routes retain their normal preflight errors.
func (a *EffectAttachment) InspectEmptyDiscard(ctx context.Context, record executor.WorktreeRecord) (bool, error) {
	s := a.store
	g, err := historicalGrant(ctx, s.db, record.LeaseToken)
	if err != nil {
		return false, err
	}
	if !inspectionDiscardGrantMatches(g, record) {
		return false, ErrConflict
	}
	var intent discardInspectionIntent
	err = s.withGate(ctx, g.Run.RunID, false, func() error {
		_, _, err := s.inspectDiscardTarget(ctx, g, Operation{}, record, &intent)
		return err
	})
	return err == nil && intent.Empty != nil, err
}

func inspectionDiscardGrantMatches(g Grant, r executor.WorktreeRecord) bool {
	return r.State == "ready" && g.Run.RunID == r.RunID && g.Run.Lease.Generation == r.LeaseGeneration &&
		g.TaskRef == r.TaskID && g.SourceRoot == r.SourceRoot
}

func findInspectionDiscardRecord(ctx context.Context, base string, req WorkspaceDiscardRequest) (executor.WorktreeRecord, error) {
	entries, err := executor.DiscoverManagedWorktrees(ctx, base, req.Source)
	if err != nil {
		return executor.WorktreeRecord{}, err
	}
	for _, entry := range entries {
		if filepath.Base(filepath.Dir(entry.RootDir)) != req.WorkspaceID {
			continue
		}
		if entry.Err != nil {
			return executor.WorktreeRecord{}, entry.Err
		}
		if entry.Record == nil || executor.ManagedWorktreeRecordDigest(*entry.Record) != req.Digest {
			return executor.WorktreeRecord{}, ErrConflict
		}
		return *entry.Record, nil
	}
	return executor.WorktreeRecord{}, errors.New("inspection-only workspace not found in this source scope")
}

func (s *Store) inspectDiscardTarget(ctx context.Context, g Grant, op Operation, record executor.WorktreeRecord, intent *discardInspectionIntent) (*executor.WorkspaceResultRef, bool, error) {
	if record.RecoveryDisposition != executor.WorktreeInspectionOnly && record.RecoveryDisposition != executor.WorktreeRecoveryUnsettled {
		return nil, false, s.discardDispositionRefusal(ctx, g, record)
	}
	if err := s.inspectionDiscardReady(ctx, g, op); err != nil {
		return nil, false, s.classifyRemovalUnresolved(ctx, g, record, op.ID, err)
	}
	if _, err := privateDirectory(filepath.Dir(record.RootDir)); err != nil {
		return nil, false, err
	}
	terminal, reportedRef, dirty, err := s.inspectionDiscardTerminal(ctx, g, record)
	if err == ErrNoWorkspaceTerminal {
		intent.BindingAuditID, err = s.settledBindingDisposition(ctx, g, op)
	}
	if err != nil {
		return nil, dirty, err
	}
	settled := intent.BindingAuditID != ""
	emptyCandidate := !dirty && !settled && record.RecoveryDisposition == executor.WorktreeRecoveryUnsettled
	if emptyCandidate {
		if terminal.Kind == "complete" {
			return nil, false, s.discardRefusal(WorkspaceDiscardCompletedRun, g, record)
		}
		if terminal.Kind != "fail" || g.Run.Placement != "adhoc" || record.ExternalEffect == nil || record.ExternalEffect.Status != "unchanged" {
			return nil, false, s.discardRefusal(WorkspaceDiscardUnsettledIneligible, g, record)
		}
	}
	intent.TerminalID, intent.TerminalKind = terminal.ID, terminal.Kind
	intent.Drain, err = s.inspectionDiscardDrain(ctx, g, record, settled)
	if err != nil {
		return nil, dirty, err
	}
	if emptyCandidate {
		if intent.Drain.joined == 0 {
			return nil, false, s.discardRefusal(WorkspaceDiscardUnsettledIneligible, g, record)
		}
		ref, err := executor.InspectManagedWorktreeEmptyDiscard(ctx, record, g.Run.Attempt)
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if err != nil || reportedRef != nil && *reportedRef != *ref {
			return nil, false, s.discardRefusal(WorkspaceDiscardUnsettledIneligible, g, record)
		}
		intent.Empty = &emptyUnsettledProof{Base: ref.BaseCommit, Joined: intent.Drain.joined}
		return ref, false, nil
	}
	if dirty && intent.Drain.joined == 0 {
		return nil, true, errors.New("dirty result requires a durable joined and drained launch")
	}
	inspect := executor.InspectManagedWorktreeDiscard
	if dirty {
		inspect = executor.InspectManagedWorktreeDirtyDiscard
	} else if settled && record.RecoveryDisposition == executor.WorktreeRecoveryUnsettled {
		inspect = executor.InspectManagedWorktreeSettledDiscard
	}
	ref, err := inspect(ctx, record)
	if err != nil {
		return nil, dirty, err
	}
	if reportedRef != nil && *reportedRef != *ref {
		return nil, dirty, ErrConflict
	}
	return ref, dirty, nil
}

func (s *Store) readInspectionDiscard(ctx context.Context, id string, req WorkspaceDiscardRequest, actor string) (g Grant, op Operation, intent discardInspectionIntent, state string, err error) {
	var token string
	op.ID = id
	err = s.db.QueryRowContext(ctx, "SELECT lease_token,kind,request_digest,payload,state FROM adhoc_operations WHERE operation_id=?", id).Scan(&token, &op.Kind, &op.Digest, &op.Payload, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return g, op, intent, "", nil
	}
	if err != nil {
		return g, op, intent, state, err
	}
	if err = op.validate(); err != nil {
		return g, op, intent, state, err
	}
	var payload operationPayload
	if err = daemonproto.DecodeClosed(op.Payload, &payload); err == nil {
		err = daemonproto.DecodeClosed(payload.Value, &intent)
	}
	if err != nil {
		return g, op, intent, state, err
	}
	if op.Kind != "reconcile" || intent.Action != discardInspectionAction || intent.WorkspaceDiscardRequest != req || intent.Actor != actor {
		return g, op, intent, state, ErrConflict
	}
	g, err = historicalGrant(ctx, s.db, token)
	if err == nil {
		err = verifyOperation(ctx, s.db, g, op)
	}
	if err == nil && g.SourceRoot != req.Source {
		err = ErrConflict
	}
	return g, op, intent, state, err
}

func (s *Store) finishInspectionDiscard(ctx context.Context, base string, g Grant, op Operation, intent discardInspectionIntent, replayed bool) (WorkspaceDiscardResult, error) {
	receipt, err := s.ReadReceipt(ctx, g, op)
	if err != nil {
		return WorkspaceDiscardResult{}, &WorkspaceDiscardIncomplete{OperationID: op.ID, State: "uncertain", Err: err}
	}
	err = s.withGate(ctx, g.Run.RunID, false, func() error {
		slot := filepath.Dir(intent.Root)
		if _, err := os.Lstat(slot); os.IsNotExist(err) {
			return nil
		} else if err != nil {
			return err
		}
		if intent.BindingAuditID != "" {
			auditID, err := s.settledBindingDisposition(ctx, g, op)
			if err != nil {
				return err
			}
			if auditID != intent.BindingAuditID {
				return ErrConflict
			}
		} else if err := s.inspectionDiscardReady(ctx, g, op); err != nil {
			return err
		}
		record, err := findInspectionDiscardRecord(ctx, base, intent.WorkspaceDiscardRequest)
		if err != nil {
			return err
		}
		if record.RootDir != intent.Root || record.Branch != intent.Branch || record.LeaseToken != g.Run.Lease.Token {
			return ErrConflict
		}
		return sourceFilesystemEffect(ctx, s.db, func() error {
			if _, err := privateDirectory(slot); err != nil {
				return err
			}
			return executor.FinalizeManagedWorktree(ctx, base, record)
		})
	})
	if err != nil {
		return WorkspaceDiscardResult{}, &WorkspaceDiscardIncomplete{OperationID: op.ID, State: "confirmed with metadata pending", Err: err}
	}
	return WorkspaceDiscardResult{WorkspaceID: intent.WorkspaceID, Discarded: true, Branch: intent.Branch, BranchRetained: true, Receipt: receipt, Replayed: replayed, Evidence: s.discardEvidenceLocation(op.ID, intent.Evidence)}, nil
}
