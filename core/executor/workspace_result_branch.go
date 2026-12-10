package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const leaseResultBranchPrefix = "refs/heads/weft/lease/"

// ResultBranchRequest selects a durable target and optionally authorizes an
// exact comparison and removal. ExpectedTarget is the raw ref OID, even for tags.
type ResultBranchRequest struct {
	Target, ExpectedTip, ExpectedTarget string
	Remove                              bool
}

func (r ResultBranchRequest) Validate() error {
	tag := strings.HasPrefix(r.Target, "refs/tags/")
	branch := strings.HasPrefix(r.Target, "refs/heads/") && !strings.HasPrefix(r.Target, "refs/heads/weft/")
	if !validEffectRefName(r.Target) || !tag && !branch {
		return errors.New("integration target must be a full local branch outside refs/heads/weft/ or a full tag ref")
	}
	if r.Remove && (!validResultObjectID(r.ExpectedTip) || !validResultObjectID(r.ExpectedTarget)) {
		return errors.New("removal requires --expected-tip and --expected-target with full object IDs from preview")
	}
	return nil
}

// ResultBranchReport holds observed Git evidence. SnapshotOID is omitted when
// unknown and null when inspection established the absence of a marker.
type ResultBranchReport struct {
	Repository   string          `json:"repository_common_dir,omitempty"`
	LeaseRef     string          `json:"lease_ref,omitempty"`
	LeaseTip     string          `json:"lease_tip,omitempty"`
	BaseCommit   string          `json:"base_commit,omitempty"`
	SnapshotOID  json.RawMessage `json:"snapshot_oid,omitempty"`
	ResultKind   string          `json:"result_kind,omitempty"`
	Target       string          `json:"integration_target"`
	TargetOID    string          `json:"target_oid,omitempty"`
	TargetCommit string          `json:"target_commit,omitempty"`
	Eligible     bool            `json:"eligible"`
	Removed      bool            `json:"removed"`
	Refusal      string          `json:"refusal_reason,omitempty"`
}

func (r ResultBranchReport) refuse(reason string, err error) (ResultBranchReport, error) {
	r.Eligible = false
	r.Refusal = reason
	return r, err
}

// InspectOrRemoveResultBranch is the Git-only operation for one receipt-backed
// result. Its caller must hold the original run's settled authority throughout.
func InspectOrRemoveResultBranch(ctx context.Context, source, base string, ref WorkspaceResultRef, req ResultBranchRequest) (ResultBranchReport, error) {
	report := ResultBranchReport{
		Repository: ref.RepositoryCommonDir, LeaseRef: ref.Branch, LeaseTip: ref.HeadCommit,
		BaseCommit: ref.BaseCommit, Target: req.Target,
	}
	if err := req.Validate(); err != nil {
		return report.refuse("invalid_request", err)
	}
	id, ok := strings.CutPrefix(ref.Branch, leaseResultBranchPrefix)
	if !ok || !validManagedWorkspaceID(id) || !validResultObjectID(ref.HeadCommit) || !validResultObjectID(ref.BaseCommit) {
		return report.refuse("terminal_evidence_unavailable", errors.New("completion receipt has an invalid managed result"))
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeLockTimeout)
	defer cancel()
	common, err := resultBranchCommonDirectory(ctx, source)
	if err != nil || common != ref.RepositoryCommonDir {
		return report.refuse("repository_unavailable", errors.Join(errors.New("source repository does not match the completion receipt"), err))
	}
	if err := ValidateManagedWorktreeLocation(source, common, base); err != nil {
		return report.refuse("workspace_evidence_unavailable", err)
	}
	unlock, err := lockWorktreeCommonDirectory(ctx, common)
	if err != nil {
		return report.refuse("repository_lock_unavailable", err)
	}
	defer unlock()
	unlockRecord, err := lockWorktreeRecordDirectory(ctx, common, id)
	if err != nil {
		return report.refuse("record_lock_unavailable", err)
	}
	defer unlockRecord()
	return inspectResultBranchLocked(ctx, source, base, id, ref, req, report)
}

func resultBranchCommonDirectory(ctx context.Context, source string) (string, error) {
	raw, err := snapshotGitOutput(ctx, source, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", err
	}
	path := strings.TrimSuffix(string(raw), "\n")
	if !filepath.IsAbs(path) {
		return "", errors.New("git common directory is not absolute")
	}
	return filepath.EvalSymlinks(path)
}

func inspectResultBranchLocked(ctx context.Context, source, base, id string, ref WorkspaceResultRef, req ResultBranchRequest, report ResultBranchReport) (ResultBranchReport, error) {
	common := ref.RepositoryCommonDir
	checkCheckout := func() (string, error) {
		return checkResultBranchCheckout(ctx, source, base, common, id, ref.Branch)
	}
	if reason, err := checkCheckout(); err != nil {
		return report.refuse(reason, err)
	}
	tip, err := readDirectResultRef(ctx, common, ref.Branch)
	if err != nil || tip != ref.HeadCommit || req.Remove && tip != req.ExpectedTip {
		return report.refuse("lease_ref_changed", errors.Join(errors.New("lease ref differs from the completed result or expected tip; inspect the saved result again"), err))
	}
	target, err := readDirectResultRef(ctx, common, req.Target)
	if err != nil {
		return report.refuse("integration_target_unavailable", err)
	}
	report.TargetOID = target
	if req.Remove && target != req.ExpectedTarget {
		return report.refuse("integration_target_changed", errors.New("integration target changed; preview again before requesting removal"))
	}
	if err := checkDiscardGitLazyFetch(ctx, common); err != nil {
		return report.refuse("snapshot_evidence_unavailable", err)
	}
	shallow, err := snapshotGitOutput(ctx, common, "rev-parse", "--is-shallow-repository")
	if err != nil || string(shallow) != "false\n" {
		return report.refuse("ancestry_unavailable", errors.Join(errors.New("cannot prove result ancestry in a shallow or unreadable repository"), err))
	}
	marker, err := FindUncommittedSnapshot(ctx, ref)
	if err != nil {
		return report.refuse("snapshot_evidence_unavailable", fmt.Errorf("inspect snapshot history: %w", err))
	}
	report.SnapshotOID = json.RawMessage("null")
	if marker != "" {
		report.SnapshotOID = json.RawMessage(strconv.Quote(marker))
		report.ResultKind = UncommittedSnapshotReason
	}
	peeled, err := snapshotGitOutput(ctx, common, "rev-parse", "--verify", target+"^{commit}")
	commit := strings.TrimSuffix(string(peeled), "\n")
	if err != nil || !validResultObjectID(commit) {
		return report.refuse("integration_target_unavailable", errors.Join(errors.New("integration target must resolve to a readable commit"), err))
	}
	report.TargetCommit = commit
	if _, err := snapshotGitOutput(ctx, common, "merge-base", "--is-ancestor", tip, commit); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			return report.refuse("tip_unreachable", errors.New("the integration target does not contain the full lease tip; keep the branch or name a durable ref that pins its exact history"))
		}
		return report.refuse("ancestry_unavailable", err)
	}
	report.Eligible = true
	if !req.Remove {
		return report, nil
	}
	recheck := func() (string, error) {
		// Compare OIDs in the transaction itself. Here we additionally refuse
		// symbolic replacements, which can resolve to the same OID.
		for _, name := range []string{ref.Branch, req.Target} {
			if _, err := readDirectResultRef(ctx, common, name); err != nil {
				return "ref_transaction_refused", err
			}
		}
		return checkCheckout()
	}
	if reason, err := compareRemoveResultBranch(ctx, common, ref.Branch, tip, req.Target, target, recheck); err != nil {
		return report.refuse(reason, err)
	}
	report.Removed = true
	return report, nil
}

func readDirectResultRef(ctx context.Context, common, name string) (string, error) {
	raw, err := snapshotGitOutput(ctx, common, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", "--", name)
	if err != nil {
		return "", err
	}
	fields := strings.Split(string(raw), "\x00")
	if len(fields) != 3 || fields[0] != name || !validResultObjectID(fields[1]) || fields[2] != "\n" {
		return "", fmt.Errorf("ref %q is missing, symbolic or unreadable", name)
	}
	return fields[1], nil
}

func checkResultBranchCheckout(ctx context.Context, source, base, common, id, branch string) (string, error) {
	fresh, err := resultBranchCommonDirectory(ctx, source)
	if err != nil || fresh != common {
		return "repository_unavailable", errors.Join(errors.New("source repository changed during inspection"), err)
	}
	group := managedEffectRecoveryGroup(base, common)
	slot := filepath.Join(group, id)
	for _, directory := range []string{base, group} {
		info, err := os.Lstat(directory)
		if os.IsNotExist(err) {
			break
		}
		if err != nil || !info.IsDir() {
			return "workspace_evidence_unavailable", errors.Join(errors.New("managed workspace directory is unreadable"), err)
		}
	}
	if _, err := os.Lstat(slot); err == nil {
		return "workspace_retained", errors.New("managed workspace slot still exists; inspect it with weft workspace recovery-list")
	} else if !os.IsNotExist(err) {
		return "workspace_evidence_unavailable", err
	}
	raw, err := snapshotGitOutput(ctx, common, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return "workspace_evidence_unavailable", err
	}
	list, ok := strings.CutSuffix(string(raw), "\x00\x00")
	if !ok {
		return "workspace_evidence_unavailable", errors.New("git worktree inventory is incomplete")
	}
	tree := filepath.Join(slot, "tree")
	for record := range strings.SplitSeq(list, "\x00\x00") {
		path, properties, _ := strings.Cut(record, "\x00")
		path, ok := strings.CutPrefix(path, "worktree ")
		if !ok || !filepath.IsAbs(path) {
			return "workspace_evidence_unavailable", errors.New("git worktree inventory has an invalid path")
		}
		if properties == "bare" {
			continue
		}
		checkedBranch, _, err := effectWorktreeProperties(properties)
		if err != nil {
			return "workspace_evidence_unavailable", err
		}
		physical, err := canonicalWorktreePath(path)
		if err != nil {
			return "workspace_evidence_unavailable", err
		}
		if filepath.FromSlash(physical) == tree || checkedBranch == branch {
			return "branch_in_use", fmt.Errorf("worktree %q still uses the result branch or its original allocation", path)
		}
		used, err := resultBranchInProgress(ctx, path, common, branch)
		if err != nil {
			return "workspace_evidence_unavailable", fmt.Errorf("inspect branch use in %q: %w", path, err)
		}
		if used {
			return "branch_in_use", fmt.Errorf("a git operation in %q still uses the result branch", path)
		}
	}
	return "", nil
}
