package weftlocal_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// reviewFreshnessWarning is the optional warning block a review result carries
// when the root's freshness could not be established (no upstream, not a git
// work tree). A nil block means the check passed silently.
type reviewFreshnessWarning struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

// reviewFreshnessResp is the subset of either review envelope the freshness
// tests assert on. The field is absent on a silent pass, so the pointer
// distinguishes "omitted" from "empty".
type reviewFreshnessResp struct {
	Status  string                  `json:"status"`
	Warning *reviewFreshnessWarning `json:"review_root_freshness"`
}

// requireProtocolCode asserts the request was refused with the named code and
// returns the structured error so the caller can assert on its message.
func requireProtocolCode(t *testing.T, err error, code string) *weftlocal.ProtocolError {
	t.Helper()
	if err == nil {
		t.Fatalf("expected refusal %s, got success", code)
	}
	var pe *weftlocal.ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected ProtocolError %s, got %T: %v", code, err, err)
	}
	if pe.Code != code {
		t.Fatalf("refusal code = %q, want %q (message: %s)", pe.Code, code, pe.Message)
	}
	return pe
}

// requireNoWarning asserts the pass was silent: the freshness field must be
// omitted, not merely empty.
func requireNoWarning(t *testing.T, resp reviewFreshnessResp, raw []byte) {
	t.Helper()
	if resp.Warning != nil {
		t.Fatalf("freshness warning must be omitted on a silent pass, got %+v; raw: %s", resp.Warning, raw)
	}
	if strings.Contains(string(raw), "review_root_freshness") {
		t.Fatalf("freshness field must be absent on a silent pass; raw: %s", raw)
	}
}

// requireWarning asserts a warning block is present, has status "warning", and
// names each of the wanted fragments (case-insensitive).
func requireWarning(t *testing.T, resp reviewFreshnessResp, raw []byte, wants ...string) {
	t.Helper()
	if resp.Warning == nil {
		t.Fatalf("expected a freshness warning, got none; raw: %s", raw)
	}
	if resp.Warning.Status != "warning" {
		t.Fatalf("warning status = %q, want %q; raw: %s", resp.Warning.Status, "warning", raw)
	}
	lower := strings.ToLower(resp.Warning.Message)
	for _, want := range wants {
		if !strings.Contains(lower, strings.ToLower(want)) {
			t.Fatalf("warning %q does not name %q; raw: %s", resp.Warning.Message, want, raw)
		}
	}
}

// freshnessGitRepo builds a real repository with one committed reviewable file
// on branch main and returns the root and the file path. No remote is wired, so
// the branch has no upstream until freshnessUpstream adds one.
func freshnessGitRepo(t *testing.T) (root, file string) {
	t.Helper()
	root = t.TempDir()
	git(t, root, "init", "-q", "-b", "main")
	file = filepath.Join(root, "review.txt")
	if err := os.WriteFile(file, []byte("Complete harmless text.\n"), 0o600); err != nil {
		t.Fatalf("write review file: %v", err)
	}
	git(t, root, "add", "review.txt")
	git(t, root, "commit", "-q", "-m", "fixture")
	return root, file
}

// freshnessUpstream creates a bare origin, wires root's main branch to track
// it, and then advances the remote by advance commits pushed from a second
// clone. root fetches so its local remote-tracking ref reflects the push while
// its HEAD does not move — the "behind after the last fetch" state. advance=0
// leaves root current with its upstream.
func freshnessUpstream(t *testing.T, root string, advance int) string {
	t.Helper()
	origin := t.TempDir()
	git(t, origin, "init", "-q", "--bare", "--initial-branch=main")
	git(t, root, "remote", "add", "origin", origin)
	git(t, root, "push", "-q", "-u", "origin", "main")
	if advance > 0 {
		other := filepath.Join(t.TempDir(), "other")
		git(t, origin, "clone", "-q", origin, other)
		for i := 0; i < advance; i++ {
			name := fmt.Sprintf("advance-%d.txt", i)
			if err := os.WriteFile(filepath.Join(other, name), []byte("advance\n"), 0o600); err != nil {
				t.Fatalf("write advance file: %v", err)
			}
			git(t, other, "add", name)
			git(t, other, "commit", "-q", "-m", "advance")
			git(t, other, "push", "-q", "origin", "main")
		}
		git(t, root, "fetch", "-q", "origin")
	}
	return origin
}

// TestReviewRootFreshnessUnscoped covers the unscoped code review path.
func TestReviewRootFreshnessUnscoped(t *testing.T) {
	t.Run("behind upstream refuses naming the count and fix", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		freshnessUpstream(t, root, 1)
		p := newCodeReviewPlugin(t, root, nil)

		_, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g"})
		pe := requireProtocolCode(t, err, "REVIEW_ROOT_BEHIND_UPSTREAM")
		for _, want := range []string{"main", "origin/main", "1", "pull --ff-only", "fetch"} {
			if !strings.Contains(strings.ToLower(pe.Message), strings.ToLower(want)) {
				t.Fatalf("refusal %q does not name %q", pe.Message, want)
			}
		}
	})

	t.Run("no upstream proceeds with a warning", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		p := newCodeReviewPlugin(t, root, nil)

		raw, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g"})
		if err != nil {
			t.Fatalf("review with no upstream must proceed: %v", err)
		}
		var resp reviewFreshnessResp
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode: %v; raw: %s", err, raw)
		}
		requireWarning(t, resp, raw, "main", "set-upstream-to", "base_ref")
	})

	t.Run("current upstream proceeds silently", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		freshnessUpstream(t, root, 0)
		p := newCodeReviewPlugin(t, root, nil)

		raw, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g"})
		if err != nil {
			t.Fatalf("review current with upstream failed: %v", err)
		}
		var resp reviewFreshnessResp
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode: %v; raw: %s", err, raw)
		}
		requireNoWarning(t, resp, raw)
	})

	t.Run("ahead of upstream proceeds silently", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		freshnessUpstream(t, root, 0)
		local := filepath.Join(root, "local.txt")
		if err := os.WriteFile(local, []byte("local\n"), 0o600); err != nil {
			t.Fatalf("write local: %v", err)
		}
		git(t, root, "add", "local.txt")
		git(t, root, "commit", "-q", "-m", "local ahead")
		p := newCodeReviewPlugin(t, root, nil)

		raw, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g"})
		if err != nil {
			t.Fatalf("review ahead of upstream failed: %v", err)
		}
		var resp reviewFreshnessResp
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode: %v; raw: %s", err, raw)
		}
		requireNoWarning(t, resp, raw)
	})

	t.Run("diverged refuses", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		freshnessUpstream(t, root, 1)
		local := filepath.Join(root, "local.txt")
		if err := os.WriteFile(local, []byte("local\n"), 0o600); err != nil {
			t.Fatalf("write local: %v", err)
		}
		git(t, root, "add", "local.txt")
		git(t, root, "commit", "-q", "-m", "local diverged")
		p := newCodeReviewPlugin(t, root, nil)

		_, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g"})
		if pe := requireProtocolCode(t, err, "REVIEW_ROOT_BEHIND_UPSTREAM"); !strings.Contains(pe.Message, "behind its upstream") {
			t.Fatalf("refusal %q does not name %q", pe.Message, "behind its upstream")
		}
	})

	t.Run("detached without base_ref refuses naming the detached state", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		git(t, root, "checkout", "-q", "--detach", "HEAD")
		p := newCodeReviewPlugin(t, root, nil)

		_, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g"})
		pe := requireProtocolCode(t, err, "REVIEW_ROOT_DETACHED")
		for _, want := range []string{"detached", "base_ref"} {
			if !strings.Contains(strings.ToLower(pe.Message), strings.ToLower(want)) {
				t.Fatalf("refusal %q does not name %q", pe.Message, want)
			}
		}
	})

	t.Run("detached with current base_ref proceeds silently", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		freshnessUpstream(t, root, 0)
		git(t, root, "checkout", "-q", "--detach", "HEAD")
		p := newCodeReviewPlugin(t, root, nil)

		raw, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g", "base_ref": "origin/main"})
		if err != nil {
			t.Fatalf("detached review with current base_ref failed: %v", err)
		}
		var resp reviewFreshnessResp
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode: %v; raw: %s", err, raw)
		}
		requireNoWarning(t, resp, raw)
	})

	t.Run("detached with behind base_ref refuses naming base and count", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		freshnessUpstream(t, root, 1)
		git(t, root, "checkout", "-q", "--detach", "HEAD")
		p := newCodeReviewPlugin(t, root, nil)

		_, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g", "base_ref": "origin/main"})
		pe := requireProtocolCode(t, err, "REVIEW_ROOT_BEHIND_BASE")
		for _, want := range []string{"origin/main", "1"} {
			if !strings.Contains(strings.ToLower(pe.Message), strings.ToLower(want)) {
				t.Fatalf("refusal %q does not name %q", pe.Message, want)
			}
		}
	})

	t.Run("unresolved base_ref refuses naming it", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		p := newCodeReviewPlugin(t, root, nil)

		_, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g", "base_ref": "no-such-ref-xyz"})
		pe := requireProtocolCode(t, err, "REVIEW_ROOT_BASE_UNRESOLVED")
		if !strings.Contains(pe.Message, "no-such-ref-xyz") {
			t.Fatalf("refusal %q does not name the base ref", pe.Message)
		}
	})

	t.Run("option-shaped base_ref is refused before reaching Git", func(t *testing.T) {
		root, file := freshnessGitRepo(t)
		p := newCodeReviewPlugin(t, root, nil)

		_, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g", "base_ref": "--output=/dev/null"})
		pe := requireProtocolCode(t, err, "INVALID_PARAMS")
		if !strings.Contains(pe.Message, "not an option") {
			t.Fatalf("refusal %q does not explain the option-shaped base_ref", pe.Message)
		}
	})

	t.Run("non-git root proceeds with a warning", func(t *testing.T) {
		root := t.TempDir()
		file := filepath.Join(root, "review.txt")
		if err := os.WriteFile(file, []byte("Complete harmless text.\n"), 0o600); err != nil {
			t.Fatalf("write: %v", err)
		}
		p := newCodeReviewPlugin(t, root, nil)

		raw, err := codeReview(t, p, map[string]any{"code_files": file, "root": root, "guidance": "g"})
		if err != nil {
			t.Fatalf("non-git root must proceed: %v", err)
		}
		var resp reviewFreshnessResp
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode: %v; raw: %s", err, raw)
		}
		requireWarning(t, resp, raw, "not inside a Git work tree")
	})
}

// TestReviewRootFreshnessReleaseScoped covers the release-scoped path. The
// scoped fixture already commits review.txt on main. Use a local upstream
// branch to model a newer commit without networking.
func TestReviewRootFreshnessReleaseScoped(t *testing.T) {
	t.Run("behind upstream refuses", func(t *testing.T) {
		p, _, root, project, release := scopedFixture(t)
		git(t, root, "checkout", "-q", "-b", "fixture-upstream")
		git(t, root, "commit", "-q", "--allow-empty", "-m", "advance upstream")
		git(t, root, "checkout", "-q", "main")
		git(t, root, "branch", "--set-upstream-to=fixture-upstream")

		_, err := reviewFromBase(t, p, root, project, release, `["review.txt"]`, "")
		if pe := requireProtocolCode(t, err, "REVIEW_ROOT_BEHIND_UPSTREAM"); !strings.Contains(pe.Message, "1 commit(s) behind") {
			t.Fatalf("refusal %q does not name %q", pe.Message, "1 commit(s) behind")
		}
	})

	t.Run("detached without base_ref refuses", func(t *testing.T) {
		p, _, root, project, release := scopedFixture(t)
		git(t, root, "checkout", "-q", "--detach", "HEAD")

		_, err := reviewFromBase(t, p, root, project, release, `["review.txt"]`, "")
		if pe := requireProtocolCode(t, err, "REVIEW_ROOT_DETACHED"); !strings.Contains(pe.Message, "detached HEAD") {
			t.Fatalf("refusal %q does not name %q", pe.Message, "detached HEAD")
		}
	})
}
