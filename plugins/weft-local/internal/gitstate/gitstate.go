// Package gitstate inspects the local git state of a worktree.
//
// This is plugin-side plumbing: weft core knows nothing about git; gates and
// handlers that need to reason about whether local code is committed and
// pushed reach for this helper directly.
package gitstate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/gitutil"
)

// State captures what we need to decide whether a worktree is ready to deploy.
type State struct {
	// Path is the absolute path to the worktree that was inspected.
	Path string
	// Branch is the currently checked-out branch (HEAD), or empty if detached.
	Branch string
	// Upstream is the configured upstream tracking ref, or empty if none.
	Upstream string
	// UncommittedFiles is the count of files reported by `git status --porcelain`.
	// Untracked files count too — the operator should make a deliberate decision
	// about them rather than leaving them dangling at deploy time.
	UncommittedFiles int
	// Ahead is the number of commits HEAD is ahead of Upstream.
	Ahead int
	// Behind is the number of commits HEAD is behind Upstream.
	Behind int
}

// IsClean reports whether there are no uncommitted or untracked files.
func (s State) IsClean() bool { return s.UncommittedFiles == 0 }

// IsPushed reports whether the local branch is even with its upstream
// (no commits ahead, no commits behind). Returns false if no upstream is
// configured — the operator must set up tracking before deploy can succeed.
func (s State) IsPushed() bool {
	return s.Upstream != "" && s.Ahead == 0 && s.Behind == 0
}

// Inspect runs git commands against the worktree at path and returns the
// resulting State. A non-nil error indicates the inspection itself failed
// (path is not a git worktree, git binary missing, etc.) — not that the
// worktree is dirty. Callers express dirty/pushed predicates via the
// returned State.
func Inspect(ctx context.Context, path string) (State, error) {
	if path == "" {
		return State{}, errors.New("gitstate.Inspect: path is empty")
	}
	st := State{Path: path}

	branch, err := gitutil.RunGit(ctx, path, 0, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return st, fmt.Errorf("rev-parse HEAD: %w", err)
	}
	branch = strings.TrimSpace(branch)
	if branch == "HEAD" {
		st.Branch = "" // detached
	} else {
		st.Branch = branch
	}

	// Upstream tracking ref. Missing upstream is not an error here — we surface
	// it via empty string and let the gate decide how to score it.
	upstream, err := gitutil.RunGit(ctx, path, 0, "rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}")
	if err == nil {
		st.Upstream = strings.TrimSpace(upstream)
	}

	porcelain, err := gitutil.RunGit(ctx, path, 0, "--no-optional-locks", "status", "--porcelain")
	if err != nil {
		return st, fmt.Errorf("status --porcelain: %w", err)
	}
	st.UncommittedFiles = countNonEmptyLines(porcelain)

	if st.Upstream != "" {
		// rev-list --left-right --count returns "ahead\tbehind" relative to
		// the upstream when invoked as @{u}...HEAD.
		out, err := gitutil.RunGit(ctx, path, 0, "rev-list", "--left-right", "--count", "@{u}...HEAD")
		if err != nil {
			return st, fmt.Errorf("rev-list ahead/behind: %w", err)
		}
		fields := strings.Fields(strings.TrimSpace(out))
		if len(fields) == 2 {
			behind, err1 := strconv.Atoi(fields[0])
			ahead, err2 := strconv.Atoi(fields[1])
			if err1 == nil && err2 == nil {
				st.Behind = behind
				st.Ahead = ahead
			}
		}
	}

	return st, nil
}

func countNonEmptyLines(s string) int {
	n := 0
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}
