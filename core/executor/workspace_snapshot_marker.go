package executor

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
)

const (
	UncommittedSnapshotReason = "uncommitted_snapshot"
	snapshotTrailerKey        = "Weft-Result-Kind"
	snapshotTrailer           = snapshotTrailerKey + ": " + UncommittedSnapshotReason + "/v1"
	snapshotEntryLimit        = 10_000
)

var errSnapshotResult = errors.New("uncommitted engine snapshot requires independent recovery")

// FindUncommittedSnapshot reads the base-exclusive history of the exact ref.
// Empty with nil error means no marker. An error means the evidence is unknown.
// Callers authorizing a write must separately fence the expected ref and head.
func FindUncommittedSnapshot(ctx context.Context, ref WorkspaceResultRef) (oid string, err error) {
	ctx, cancel := context.WithTimeout(ctx, worktreeLockTimeout)
	defer cancel()
	if !filepath.IsAbs(ref.RepositoryCommonDir) || !strings.HasPrefix(ref.Branch, "refs/heads/weft/lease/") ||
		!validResultObjectID(ref.BaseCommit) || !validResultObjectID(ref.HeadCommit) {
		return "", errors.New("invalid managed snapshot reference")
	}
	repo := ref.RepositoryCommonDir
	if err := checkDiscardGitLazyFetch(ctx, repo); err != nil {
		return "", err
	}
	if err := verifySnapshotTip(ctx, ref); err != nil {
		return "", err
	}
	tips, err := snapshotGitOutput(ctx, repo, "rev-parse", ref.BaseCommit+"^{commit}", ref.HeadCommit+"^{commit}")
	if err != nil || string(tips) != ref.BaseCommit+"\n"+ref.HeadCommit+"\n" {
		return "", errors.New("managed snapshot base or head is unreadable")
	}
	if ref.BaseCommit == ref.HeadCommit {
		return "", nil
	}
	if _, err := snapshotGitOutput(ctx, repo, "merge-base", "--is-ancestor", ref.BaseCommit, ref.HeadCommit); err != nil {
		return "", errors.New("managed snapshot ancestry is unproven")
	}
	data, err := snapshotGitOutput(ctx, repo, "log", "--topo-order", "--max-count=10001",
		"--format=%H%x00%(trailers:key="+snapshotTrailerKey+",only,unfold,separator=%x1f)%x00",
		ref.BaseCommit+".."+ref.HeadCommit, "--")
	if err != nil {
		return "", err
	}
	for count := 0; len(data) != 0; count++ {
		if count == snapshotEntryLimit {
			return "", errors.New("managed snapshot history exceeds inspection bound")
		}
		id, rest, idOK := bytes.Cut(data, []byte{0})
		trailer, rest, trailerOK := bytes.Cut(rest, []byte{0})
		if !idOK || !trailerOK || !validResultObjectID(string(id)) || len(rest) == 0 || rest[0] != '\n' {
			return "", errors.New("incomplete managed snapshot history")
		}
		data = rest[1:]
		if len(trailer) == 0 {
			continue
		}
		if string(trailer) != snapshotTrailer {
			return "", errors.New("unknown managed snapshot marker")
		}
		if oid == "" {
			oid = string(id)
		}
	}
	if err := verifySnapshotTip(ctx, ref); err != nil {
		return "", err
	}
	return oid, nil
}

func verifySnapshotTip(ctx context.Context, ref WorkspaceResultRef) error {
	out, err := snapshotGitOutput(ctx, ref.RepositoryCommonDir, "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(symref)", "--", ref.Branch)
	if err != nil {
		return err
	}
	if string(out) != ref.Branch+"\x00"+ref.HeadCommit+"\x00\n" {
		return errors.New("managed snapshot ref is missing, symbolic or moved")
	}
	return nil
}

func refuseUncommittedSnapshot(ctx context.Context, ref WorkspaceResultRef) error {
	oid, err := FindUncommittedSnapshot(ctx, ref)
	if err != nil {
		return err
	}
	if oid != "" {
		return errSnapshotResult
	}
	return nil
}

// InspectRetainedSnapshot offers recovery disclosure from a checked allocation's
// current marked tip when its journal observation could not be written.
func InspectRetainedSnapshot(ctx context.Context, record WorktreeRecord) (*WorkspaceResultRef, error) {
	if _, ok := record.LeaseReference(); !ok || record.State != worktreeRecordReady ||
		record.Branch != "weft/lease/"+record.WorkspaceID ||
		(record.RecoveryDisposition != WorktreeInspectionOnly && record.RecoveryDisposition != WorktreeRecoveryUnsettled) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, snapshotReadbackBudget)
	defer cancel()
	ref := WorkspaceResultRef{RepositoryCommonDir: record.CommonDir, Branch: "refs/heads/" + record.Branch, BaseCommit: record.BaseCommit}
	data, err := snapshotGitOutput(ctx, record.CommonDir, "for-each-ref", "--format=%(objectname)", "--", ref.Branch)
	if err != nil {
		return nil, err
	}
	ref.HeadCommit = strings.TrimSpace(string(data))
	if ref.HeadCommit == "" || ref.HeadCommit == ref.BaseCommit {
		return nil, nil
	}
	oid, err := FindUncommittedSnapshot(ctx, ref)
	if err != nil || oid != ref.HeadCommit {
		return nil, err
	}
	run, err := snapshotGitOutput(ctx, record.CommonDir, "show", "-s", "--format=%(trailers:key=Weft-Run-ID,valueonly,unfold,separator=%x1f)", oid)
	if err != nil {
		return nil, err
	}
	if strings.TrimSuffix(string(run), "\n") != record.RunID {
		return nil, errors.New("snapshot marker belongs to a different run")
	}
	return &ref, nil
}
