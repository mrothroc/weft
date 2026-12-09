package gitland

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	wire "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/gitutil"
)

const gitTimeout = 45 * time.Second

var remoteName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// landRemotePrefix names the command-line-only remote used for a landing push.
const landRemotePrefix = "weft-land-"

func git(ctx context.Context, directory string, args ...string) (string, error) {
	return runGit(ctx, directory, "", args...)
}

func runGit(ctx context.Context, directory, stdin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false"}, args...)...)
	cmd.Dir = directory
	cmd.Env = append(cmd.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_EDITOR=true", "GIT_NO_REPLACE_OBJECTS=1",
		"GIT_ASKPASS="+os.DevNull, "SSH_ASKPASS="+os.DevNull, "SSH_ASKPASS_REQUIRE=force")
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = time.Second
	out, err := gitutil.RunGitCommand(cmd)
	return strings.TrimSpace(out), err
}

type endpoint struct {
	locator string
	local   bool
}

func (e endpoint) identity() string {
	if e.local {
		return digest("local", e.locator)
	}
	return digest("remote", e.locator)
}

func resolveEndpoint(ctx context.Context, project, repository string, target bool) (endpoint, error) {
	reason := wire.GitLandSourceUnavailable
	if target {
		reason = wire.GitLandTargetUnavailable
	}
	if filepath.IsAbs(repository) {
		root, err := filepath.EvalSymlinks(repository)
		if err != nil || root != repository {
			return endpoint{}, refuse(reason, "repository path is not canonical")
		}
		if !target {
			if root == project {
				return endpoint{project, true}, nil
			}
			// Retained results identify the source by its canonical Git common directory.
			if common, err := executor.WorktreeCommonDirectory(ctx, project); err == nil && root == common {
				return endpoint{project, true}, nil
			}
		}
		if bare, err := git(ctx, root, "rev-parse", "--is-bare-repository"); err != nil || bare != "true" {
			return endpoint{}, refuse(reason, "a direct repository outside the source checkout must be bare")
		}
		return endpoint{root, true}, nil
	}
	if !remoteName.MatchString(repository) {
		return endpoint{}, refuse(reason, "repository must select a configured remote or a local path")
	}
	args := []string{"remote", "get-url", "--all"}
	if target {
		args = append(args, "--push")
	}
	url, err := git(ctx, project, append(args, repository)...)
	if err != nil || url == "" || strings.ContainsAny(url, "\r\n") {
		return endpoint{}, refuse(reason, "remote must resolve to one endpoint")
	}
	return endpoint{locator: url}, nil
}

func (e endpoint) ref(ctx context.Context, project, ref string) (string, error) {
	if e.local {
		// A target is a direct ref. Refuse symbolic aliases to another branch.
		if _, err := git(ctx, e.locator, "symbolic-ref", "-q", ref); err == nil {
			return "", errors.New("symbolic ref")
		}
		return git(ctx, e.locator, "show-ref", "--hash", "--verify", ref)
	}
	out, err := git(ctx, project, "ls-remote", "--exit-code", "--refs", "--", e.locator, ref)
	if err != nil {
		return "", err
	}
	oid, name, ok := strings.Cut(out, "\t")
	if !ok || name != ref || !objectID.MatchString(oid) {
		return "", errors.New("remote did not identify the exact ref")
	}
	return oid, nil
}

var objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func objectTree(ctx context.Context, directory, commit string) (string, error) {
	out, err := git(ctx, directory, "rev-parse", "--verify", commit+"^{tree}")
	if err != nil || !objectID.MatchString(out) {
		return "", errors.New("commit tree unavailable")
	}
	return out, nil
}

func (op operation) importTree(ctx context.Context, from endpoint, ref, oid string) (string, error) {
	if tree, err := objectTree(ctx, op.project, oid); err == nil {
		return tree, nil
	}
	// Fetch only the objects of the named ref. The explicit refspec has no
	// destination and --refmap= disables the configured-refspec mapping, so
	// neither local nor remote-tracking refs move; --no-write-fetch-head keeps
	// FETCH_HEAD unchanged. The tree read afterwards is pinned by oid.
	if _, err := git(ctx, op.project, "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--refmap=", "--", from.locator, ref); err != nil {
		return "", err
	}
	return objectTree(ctx, op.project, oid)
}

func (a allocation) prepare(ctx context.Context, req wire.GitLandPrepareRequest, target, source endpoint) (wire.GitLandPrepareResponse, error) {
	var out wire.GitLandPrepareResponse
	targetHead, err := target.ref(ctx, a.project, req.Scope.TargetRef)
	if err != nil {
		return out, refuse(wire.GitLandTargetUnavailable, "cannot resolve target ref")
	}
	if targetHead != req.ExpectedTargetOID {
		return out, refuse(wire.GitLandTargetMoved, "target no longer has the expected head")
	}
	sourceHead, err := source.ref(ctx, a.project, req.Source.Ref)
	if err != nil {
		return out, refuse(wire.GitLandSourceUnavailable, "cannot resolve source ref")
	}
	if sourceHead != req.Source.HeadOID {
		return out, refuse(wire.GitLandSourceMoved, "source no longer has the expected head")
	}
	baseTree, err := a.importTree(ctx, target, req.Scope.TargetRef, targetHead)
	if err != nil {
		return out, refuse(wire.GitLandTargetUnavailable, "cannot import target commit")
	}
	if _, err := a.importTree(ctx, source, req.Source.Ref, sourceHead); err != nil {
		return out, refuse(wire.GitLandSourceUnavailable, "cannot import source commit")
	}
	if isAncestor(ctx, a.project, sourceHead, targetHead) {
		return out, refuse(wire.GitLandAlreadyOnTarget, "source is already reachable from target")
	}
	base := req.Source.BaseOID
	merges, err := git(ctx, a.project, "rev-list", "--max-count=1", "--merges", base+".."+sourceHead)
	if err != nil || merges != "" || !isAncestor(ctx, a.project, base, sourceHead) {
		return out, refuse(wire.GitLandUnsupportedHistory, "source interval requires a reachable base and linear history")
	}
	for _, pin := range []struct{ name, oid string }{{"base", targetHead}, {"source", sourceHead}} {
		if err := a.pin(ctx, pin.name, pin.oid); err != nil {
			return out, err
		}
	}
	if err := executor.AddDetachedWorktree(ctx, a.project, a.root, sourceHead); err != nil {
		return out, refuse(wire.GitLandFailed, "cannot provision detached landing worktree")
	}
	_, err = git(ctx, a.root, "-c", "rerere.enabled=false", "-c", "rebase.autoStash=false", "-c", "rebase.updateRefs=false",
		"-c", "commit.gpgSign=false", "rebase", "--merge", "--no-fork-point", "--onto", targetHead, base)
	if err != nil {
		return out, a.abortRebase(ctx)
	}
	candidate, err := git(ctx, a.root, "rev-parse", "--verify", "HEAD")
	if err != nil || !isAncestor(ctx, a.project, targetHead, candidate) {
		return out, refuse(wire.GitLandFailed, "cannot prove the rebased candidate is a fast-forward")
	}
	tree, err := objectTree(ctx, a.root, candidate)
	if err != nil {
		return out, refuse(wire.GitLandFailed, "cannot read the rebased candidate tree")
	}
	if tree == baseTree {
		return out, refuse(wire.GitLandEmptyRebase, "rebased source produces no target tree change")
	}
	if err := a.pin(ctx, "candidate", candidate); err != nil {
		return out, err
	}
	return wire.GitLandPrepareResponse{
		GitLandPrepareRequest: req, CandidateOID: candidate, CandidateTreeOID: tree,
		WorkspaceHandle: a.handle, VerificationRoot: a.root,
	}, nil
}

func (a allocation) abortRebase(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
	defer cancel()
	conflicts, conflictErr := git(ctx, a.root, "ls-files", "--unmerged")
	state, err := git(ctx, a.root, "rev-parse", "--path-format=absolute", "--git-path", "rebase-merge")
	if err != nil {
		return refuse(wire.GitLandCleanupUnconfirmed, "cannot inspect landing rebase state")
	}
	if _, err := os.Lstat(state); err == nil {
		if _, err := git(ctx, a.root, "rebase", "--abort"); err != nil {
			return refuse(wire.GitLandCleanupUnconfirmed, "cannot abort landing rebase")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return refuse(wire.GitLandCleanupUnconfirmed, "cannot inspect landing rebase state")
	}
	if conflictErr == nil && conflicts != "" {
		return refuse(wire.GitLandRebaseConflict, "source conflicts with target during rebase")
	}
	return refuse(wire.GitLandFailed, "rebase did not complete")
}

func (a allocation) pin(ctx context.Context, name, oid string) error {
	zero := strings.Repeat("0", len(oid))
	if _, err := git(ctx, a.project, "update-ref", "--no-deref", a.refPrefix+name, oid, zero); err != nil {
		return refuse(wire.GitLandFailed, "cannot pin the landing object")
	}
	return nil
}

func isAncestor(ctx context.Context, repo, base, head string) bool {
	if !objectID.MatchString(base) || !objectID.MatchString(head) {
		return false
	}
	_, err := git(ctx, repo, "merge-base", "--is-ancestor", base, head)
	return err == nil
}

func (a allocation) validateApply(ctx context.Context, req wire.GitLandApplyRequest, record allocationRecord) (endpoint, endpoint, error) {
	target, err := resolveEndpoint(ctx, a.project, req.Scope.Repository, true)
	if err != nil {
		return target, endpoint{}, err
	}
	if target.identity() != record.Target {
		return target, endpoint{}, refuse(wire.GitLandTargetMoved, "configured target endpoint changed after preparation")
	}
	source, err := resolveEndpoint(ctx, a.project, req.Source.Repository, false)
	if err != nil {
		return target, source, err
	}
	oid, err := source.ref(ctx, a.project, req.Source.Ref)
	if err != nil {
		return target, source, refuse(wire.GitLandSourceUnavailable, "cannot recheck source head")
	}
	if oid != req.Source.HeadOID || source.identity() != record.Source {
		return target, source, refuse(wire.GitLandSourceMoved, "source changed after preparation")
	}
	tree, treeErr := objectTree(ctx, a.project, req.CandidateOID)
	head, headErr := git(ctx, a.root, "rev-parse", "--verify", "HEAD")
	resolved, pathErr := filepath.EvalSymlinks(a.root)
	status, statusErr := git(ctx, a.root, "status", "--porcelain=v1", "--untracked-files=no")
	if treeErr != nil || headErr != nil || pathErr != nil || statusErr != nil || resolved != a.root ||
		tree != req.VerifiedTreeOID || head != req.CandidateOID || status != "" ||
		!isAncestor(ctx, a.project, req.ExpectedTargetOID, req.CandidateOID) {
		return target, source, refuse(wire.GitLandCandidateChanged, "verified checkout or candidate changed")
	}
	return target, source, nil
}

func (a allocation) updateTarget(ctx context.Context, req wire.GitLandApplyRequest, target, source endpoint) *transport.ProtocolError {
	if target.local {
		return a.updateLocal(ctx, req, target, source)
	}
	// Push through a remote that exists only on the command line: it has a URL
	// but no fetch refspec, so the repository has no remote-tracking mapping for
	// it and no tracking ref can move. This matters on git 2.56 (commit 93775e35b
	// "remote: find tracking branches for URL push destinations"), which otherwise
	// updates the one configured remote whose push URL matches an unconfigured URL
	// destination. A land must never move the operator's refs/remotes/* refs.
	name := landRemotePrefix + a.handle
	if err := a.checkRemoteNameFree(ctx, name); err != nil {
		return err
	}
	lease := "--force-with-lease=" + req.Scope.TargetRef + ":" + req.ExpectedTargetOID
	out, err := git(ctx, a.project, "-c", "remote."+name+".url="+target.locator,
		"push", "--porcelain", "--no-follow-tags", "--recurse-submodules=no", lease,
		"--", name, req.CandidateOID+":"+req.Scope.TargetRef)
	var gitErr *gitutil.Error
	if errors.As(err, &gitErr) {
		out = gitErr.Stdout
	}
	for line := range strings.SplitSeq(out, "\n") {
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 || !strings.HasSuffix(parts[1], ":"+req.Scope.TargetRef) {
			continue
		}
		switch parts[0] {
		case " ":
			if err == nil {
				return nil
			}
		case "=":
			return refuse(wire.GitLandTargetMoved, "target is already at the candidate instead of the expected head")
		case "!":
			if parts[2] == "[rejected] (stale info)" {
				return refuse(wire.GitLandTargetMoved, "target lease was rejected")
			}
			if oid, readErr := target.ref(ctx, a.project, req.Scope.TargetRef); readErr == nil && oid != req.ExpectedTargetOID {
				return refuse(wire.GitLandTargetMoved, "target moved while applying the pinned update")
			}
			return refuse(wire.GitLandFailed, "remote rejected the target update")
		}
	}
	return refuse(wire.GitLandWriteUnconfirmed, "no definite acknowledgment of the target update")
}

// checkRemoteNameFree refuses before any write if repository config already
// holds a key under remote.<name>, so a pre-existing fetch refspec or pushurl
// cannot leak into the command-line remote and reintroduce tracking updates.
func (a allocation) checkRemoteNameFree(ctx context.Context, name string) *transport.ProtocolError {
	if !remoteName.MatchString(name) {
		return refuse(wire.GitLandFailed, "derived landing remote name is invalid")
	}
	pattern := "^remote\\." + regexp.QuoteMeta(name) + "\\."
	out, err := git(ctx, a.project, "config", "--get-regexp", pattern)
	if err == nil {
		return refuse(wire.GitLandFailed, "repository config already defines the landing remote "+name)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && out == "" {
		return nil
	}
	return refuse(wire.GitLandFailed, "cannot verify the landing remote name is unused")
}

func (a allocation) updateLocal(ctx context.Context, req wire.GitLandApplyRequest, target, source endpoint) *transport.ProtocolError {
	if _, err := git(ctx, target.locator, "fetch", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "--refmap=",
		"--", a.project, a.refPrefix+"candidate"); err != nil {
		return refuse(wire.GitLandFailed, "cannot import the candidate into the bare target")
	}
	input := "start\n"
	if target == source {
		input += "option no-deref\nverify " + req.Source.Ref + " " + req.Source.HeadOID + "\n"
	}
	input += "option no-deref\nupdate " + req.Scope.TargetRef + " " + req.CandidateOID + " " + req.ExpectedTargetOID + "\nprepare\ncommit\n"
	if _, err := runGit(ctx, target.locator, input, "update-ref", "--stdin"); err != nil {
		if oid, readErr := target.ref(ctx, a.project, req.Scope.TargetRef); readErr == nil && oid != req.ExpectedTargetOID && oid != req.CandidateOID {
			return refuse(wire.GitLandTargetMoved, "target compare-and-swap was refused")
		}
		if target == source {
			if oid, readErr := source.ref(ctx, a.project, req.Source.Ref); readErr == nil && oid != req.Source.HeadOID {
				return refuse(wire.GitLandSourceMoved, "source compare-and-swap was refused")
			}
		}
		return refuse(wire.GitLandWriteUnconfirmed, "local update did not confirm the target write")
	}
	return nil
}
