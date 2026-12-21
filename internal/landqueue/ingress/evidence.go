package ingress

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/storepaths"
)

// ResolveCompletion is shared by ingress and the coordinator. The latter
// independently resolves the delivery even when an inbox item was supplied.
func ResolveCompletion(ctx context.Context, dbPath, project, id string, attempt int) (adhoclease.LandResultEvidence, wire.GitLandSource, error) {
	evidence, err := adhoclease.ReadLandResult(ctx, dbPath, project, id, attempt)
	if err != nil {
		return adhoclease.LandResultEvidence{}, wire.GitLandSource{}, fmt.Errorf("no usable ad hoc terminal finalizer record: %w", err)
	}
	return checkedSource(ctx, dbPath, project, evidence)
}

func checkedSource(ctx context.Context, dbPath, project string, evidence adhoclease.LandResultEvidence) (adhoclease.LandResultEvidence, wire.GitLandSource, error) {
	author, err := runstate.New(dbPath).InspectLandingAuthor(ctx, project, evidence.Binding)
	if err != nil {
		return adhoclease.LandResultEvidence{}, wire.GitLandSource{}, fmt.Errorf("verify recorded stage attribution: %w", err)
	}
	if evidence.Actor != "" && author != "" && evidence.Actor != author {
		return adhoclease.LandResultEvidence{}, wire.GitLandSource{}, errors.New("recorded stage author differs from the terminal finalizer actor")
	}
	ref := evidence.Ref
	if err := executor.ValidateWorkspaceResultRef(ctx, &ref); err != nil {
		return adhoclease.LandResultEvidence{}, wire.GitLandSource{}, fmt.Errorf("retained ref %q does not prove recorded head %s: %w", ref.Branch, ref.HeadCommit, err)
	}
	source := wire.GitLandSource{
		Repository: ref.RepositoryCommonDir,
		Ref:        ref.Branch,
		BaseOID:    ref.BaseCommit,
		HeadOID:    ref.HeadCommit,
	}
	return evidence, source, nil
}

// Candidate is the bounded projection of the accepted terminal event. No
// lease token, raw event or approval is carried across the handoff.
type Candidate struct {
	Project    string                      `json:"project"`
	SourceRoot string                      `json:"source_root"`
	Source     wire.GitLandSource          `json:"source"`
	RunID      string                      `json:"run_id"`
	Attempt    int                         `json:"attempt"`
	TaskID     string                      `json:"task_id,omitempty"`
	Owner      string                      `json:"plugin_owner,omitempty"`
	StoreID    string                      `json:"store_id,omitempty"`
	Actor      string                      `json:"actor,omitempty"`
	Executor   string                      `json:"executor"`
	Engine     *executor.EngineProvenance  `json:"engine,omitempty"`
	Kind       executor.TerminalReportKind `json:"kind"`
	Reason     string                      `json:"reason,omitempty"`
	Validation string                      `json:"validation"`
	EventID    string                      `json:"event_id"`
	Sequence   uint64                      `json:"sequence"`
	Digest     string                      `json:"payload_sha256"`
}

type Item struct {
	Version int    `json:"version"`
	State   string `json:"state"`
	Key     string `json:"key"`
	Candidate
	ReceiptRef string                 `json:"receipt_ref,omitempty"`
	OwnerScope *wire.AdhocEffectScope `json:"owner_scope,omitempty"`
}

func (s Store) valid(c Candidate) bool {
	if c.Project != s.Project || c.Source.Repository != s.Repository || c.SourceRoot == "" || c.RunID == "" ||
		c.Attempt < 1 || c.EventID == "" || c.Sequence == 0 || !ValidKey(c.Digest) ||
		c.Source.Ref == "" || c.Source.BaseOID == "" || c.Source.HeadOID == "" {
		return false
	}
	if c.TaskID == "" && (c.Owner != "" || c.StoreID != "" || c.Actor != "") {
		return false
	}
	if c.TaskID != "" && (c.Owner == "" || c.StoreID == "" || c.Actor == "") {
		return false
	}
	if c.Engine != nil && c.Engine.RunID != c.RunID {
		return false
	}
	switch c.Kind {
	case executor.TerminalReportComplete:
		return c.Validation == "validated" && c.Reason == ""
	case executor.TerminalReportEscalate:
		return c.Source.HeadOID != c.Source.BaseOID && c.Reason == executor.EscalationReasonHumanReviewRequest &&
			(c.Validation == "observed-committed-head" || c.Validation == "validated")
	}
	return false
}

func proofError(err error) error {
	var dbError interface{ Code() int }
	var pathError *os.PathError
	if errors.As(err, &dbError) || errors.As(err, &pathError) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrRefused, err)
}

// Prove rechecks the exact attempt and live Git tuple. An escalation has
// execution evidence only and cannot supply a completion receipt.
func (s Store) Prove(ctx context.Context, c Candidate) (Item, error) {
	if !s.valid(c) {
		return Item{}, ErrRefused
	}
	db := filepath.Join(s.Project, storepaths.DirName, storepaths.DaemonDBFileName)
	item := Item{Version: 1, Key: s.Key(c.RunID, c.Attempt), State: Pending, Candidate: c}
	ref := executor.WorkspaceResultRef{RepositoryCommonDir: c.Source.Repository, Branch: c.Source.Ref, BaseCommit: c.Source.BaseOID, HeadCommit: c.Source.HeadOID}
	if err := executor.ValidateManagedStartResult(ctx, c.SourceRoot, &ref); err != nil {
		return Item{}, proofError(err)
	}
	if c.Kind == executor.TerminalReportEscalate {
		inspected, err := adhoclease.InspectTerminal(ctx, db, c.RunID)
		if err != nil {
			return Item{}, proofError(err)
		}
		if inspected.Kind != string(c.Kind) || inspected.Attempt != uint64(c.Attempt) || inspected.Snapshot != nil {
			return Item{}, ErrRefused
		}
		if err := executor.ValidateWorkspaceResultRef(ctx, &ref); err != nil {
			return Item{}, proofError(err)
		}
		return item, nil
	}
	evidence, source, err := ResolveCompletion(ctx, db, c.SourceRoot, c.RunID, c.Attempt)
	if err != nil {
		return Item{}, proofError(err)
	}
	if source != c.Source || evidence.Binding.TaskID != c.TaskID || (c.TaskID != "" && evidence.Actor != c.Actor) {
		return Item{}, ErrRefused
	}
	item.ReceiptRef, item.OwnerScope = evidence.OperationID, evidence.OwnerScope
	if !item.receiptMatches() {
		return Item{}, ErrRefused
	}
	return item, nil
}

func (item Item) receiptMatches() bool {
	scope := item.OwnerScope
	if item.Kind == executor.TerminalReportEscalate {
		return scope == nil && item.ReceiptRef == ""
	}
	if item.ReceiptRef == "" {
		return false
	}
	if item.TaskID == "" {
		return scope == nil
	}
	return scope != nil && scope.SourceRoot == item.SourceRoot && scope.TaskRef == item.TaskID &&
		scope.Audience == item.Owner && scope.StoreID == item.StoreID
}

// ResolveReviewStop requires a real task attachment even though the immutable
// inbox record carries no completion receipt.
func ResolveReviewStop(ctx context.Context, db string, c Candidate) (adhoclease.LandResultEvidence, error) {
	if c.Kind != executor.TerminalReportEscalate || c.Reason != executor.EscalationReasonHumanReviewRequest {
		return adhoclease.LandResultEvidence{}, ErrRefused
	}
	ref := executor.WorkspaceResultRef{RepositoryCommonDir: c.Source.Repository, Branch: c.Source.Ref, BaseCommit: c.Source.BaseOID, HeadCommit: c.Source.HeadOID}
	e, err := adhoclease.ReadReviewStop(ctx, db, c.SourceRoot, c.RunID, c.Attempt, ref)
	if err != nil {
		return e, err
	}
	scope := e.OwnerScope
	if scope == nil || scope.SourceRoot != c.SourceRoot || scope.TaskRef != c.TaskID || scope.Audience != c.Owner || scope.StoreID != c.StoreID || e.Actor != c.Actor || e.Binding.TaskID != c.TaskID {
		return e, ErrRefused
	}
	_, _, err = checkedSource(ctx, db, c.SourceRoot, e)
	return e, err
}
