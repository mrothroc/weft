package weftlocal

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
)

// reviewRootWarningKey is the result-map key both review paths carry when the
// root's freshness could not be established. It is omitted on a silent pass.
const reviewRootWarningKey = "review_root_freshness"

// reviewRootFreshness checks that the resolved review root is at least as new
// as what it will be merged or deployed into, so a stale checkout cannot grade
// a tree that does not contain the change and return a clean verdict.
//
// The comparison uses the local remote-tracking ref (or base_ref when
// supplied), never a fetch: a review is a read, and going to the network would
// make the verdict depend on remote state the caller did not choose. The
// message therefore names the last-fetch basis so a caller can fetch and retry.
//
// It returns a warning message when freshness could not be established (no
// upstream, or not a Git work tree) and a non-nil *ProtocolError when the root
// is stale. A non-empty warning and a nil error means the caller proceeds but
// records the warning in its result. An empty warning and nil error is a silent
// pass.
func reviewRootFreshness(ctx context.Context, root, baseRef string) (string, *ProtocolError) {
	inside, err := releasecode.Git(ctx, root, 64, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(string(inside)) != "true" {
		return fmt.Sprintf("review root %q is not inside a Git work tree; review root freshness was not checked.", root), nil
	}

	if base := strings.TrimSpace(baseRef); base != "" {
		// base_ref reaches Git as an argument; a leading dash would be read as
		// an option, so it is refused rather than passed through.
		if strings.HasPrefix(base, "-") {
			return "", &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("base_ref %q: must name a branch, tag or commit, not an option", base)}
		}
		if _, err := releasecode.Git(ctx, root, 256, "rev-parse", "--verify", "--quiet", base+"^{commit}"); err != nil {
			return "", &ProtocolError{Code: "REVIEW_ROOT_BASE_UNRESOLVED", Message: fmt.Sprintf("review root %q: base_ref %q does not resolve to a commit in the checkout. Pass a branch, tag or commit that exists here.", root, base)}
		}
		behind, perr := commitsBehind(ctx, root, base)
		if perr != nil {
			return "", perr
		}
		if behind > 0 {
			return "", &ProtocolError{Code: "REVIEW_ROOT_BEHIND_BASE", Message: fmt.Sprintf("review root %q is %d commit(s) behind base_ref %q. The comparison uses the last fetch, not the remote's current state. Update the checkout so it contains base_ref (on a branch, `git -C %q pull --ff-only` or rebase; on a detached HEAD, check out a commit that contains it), then re-run.", root, behind, base, root)}
		}
		return "", nil
	}

	branch, err := releasecode.Git(ctx, root, 256, "symbolic-ref", "--short", "--quiet", "HEAD")
	if err != nil {
		return "", &ProtocolError{Code: "REVIEW_ROOT_DETACHED", Message: fmt.Sprintf("review root %q has a detached HEAD: a CI checkout or gate worktree cannot be compared with an upstream. Check out the branch you will merge or deploy, or pass base_ref to compare against a specific commit, then re-run.", root)}
	}
	name := strings.TrimSpace(string(branch))

	upstreamOut, err := reviewUpstream(ctx, root)
	if err != nil {
		return fmt.Sprintf("review root %q is on branch %q, which has no upstream configured; review root freshness was not verified against a remote. Set one with `git -C %q branch --set-upstream-to=<remote>/%s`, or pass base_ref, then re-run.", root, name, root, name), nil
	}
	upstream := strings.TrimSpace(string(upstreamOut))

	behind, perr := commitsBehind(ctx, root, "@{upstream}")
	if perr != nil {
		return "", perr
	}
	if behind > 0 {
		return "", &ProtocolError{Code: "REVIEW_ROOT_BEHIND_UPSTREAM", Message: fmt.Sprintf("review root %q is on branch %q, which is %d commit(s) behind its upstream %q. The comparison uses the last fetch, not the remote's current state. Fetch and update the checkout before reviewing (`git -C %q pull --ff-only`, or fetch and rebase), then re-run.", root, name, behind, upstream, root)}
	}
	return "", nil
}

func reviewUpstream(ctx context.Context, root string) ([]byte, error) {
	return releasecode.Git(ctx, root, 256, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{upstream}")
}

// commitsBehind counts the commits reachable from ref but not from HEAD. A
// positive count means HEAD is behind ref, so the reviewed tree lacks changes
// already in ref.
func commitsBehind(ctx context.Context, root, ref string) (int, *ProtocolError) {
	out, err := releasecode.Git(ctx, root, 256, "rev-list", "--count", "HEAD.."+ref)
	if err != nil {
		return 0, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("review root freshness: count commits behind %q: %v", ref, err)}
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, &ProtocolError{Code: "INTERNAL", Message: fmt.Sprintf("review root freshness: parse commit count for %q: %v", ref, err)}
	}
	return n, nil
}
