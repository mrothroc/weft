package weftlocal_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

// These tests pin the v7.18 (PR #346, design KB a58c53a6) MCP code-review
// path-resolution defense on the LIVE stdio handler (plugins/weft-local/
// handlers_code.go). The original 3-layer implementation lived in the now-
// deleted EmbeddedTransport CodeTool (plugins/weft-local/tools/code.go, removed
// in CL7 #740) and was lost in that refactor — these tests exist so the
// behavior cannot silently regress again.
//
// Scope here: Layer 1 (relative code_files rejected with the daemon-CWD
// diagnostic) and Layer 3 (the `path_resolution` envelope on a successful review). Layer 2
// in the current architecture is the `root` parameter (already covered by
// TestCodeReview_HonorsRootParam et al. in code_review_root_test.go), which
// superseded the v7.18 `working_dir` param as the relative-resolution anchor.

// TestCodeReview_Layer1_RelativeCodeFilesRejectedWithDaemonCWDDiagnostic pins
// Layer 1: a relative code_files entry sent with no root is rejected, and the
// diagnostic must name (a) the daemon's frozen-at-startup CWD and (b) the
// remediation. A bare "must be an absolute path" message (the regressed state)
// fails this test because it carries neither the daemon CWD nor the root hint.
func TestCodeReview_Layer1_RelativeCodeFilesRejectedWithDaemonCWDDiagnostic(t *testing.T) {
	projectRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(projectRoot, "sample.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write sample: %v", err)
	}

	p := newCodeReviewPlugin(t, projectRoot, nil)

	_, err := codeReview(t, p, map[string]any{
		"code_files": "sample.go", // relative, no root supplied
		"guidance":   "relative code_files must be rejected with the daemon-CWD diagnostic",
	})
	if err == nil {
		t.Fatal("expected rejection for a relative code_files entry, got success")
	}
	msg := err.Error()

	// Layer 1 contract pieces — assert each so removing any one fails loudly.
	if !strings.Contains(msg, "sample.go") {
		t.Errorf("diagnostic should name the offending entry; got: %s", msg)
	}
	if !strings.Contains(strings.ToLower(msg), "absolute") {
		t.Errorf("diagnostic should state the absolute-path requirement; got: %s", msg)
	}
	// (a) names the daemon's frozen CWD (the project root the daemon was
	// configured with) — this is what distinguishes the restored diagnostic
	// from the bare "must be an absolute path" regression.
	if !strings.Contains(msg, projectRoot) {
		t.Errorf("diagnostic should name the daemon's CWD %q so an agent can self-diagnose; got: %s", projectRoot, msg)
	}
	if !strings.Contains(strings.ToLower(msg), "daemon") {
		t.Errorf("diagnostic should mention the daemon (CWD-mismatch failure mode); got: %s", msg)
	}
	// (b) points to the remediation — the `root` parameter anchors relatives.
	if !strings.Contains(strings.ToLower(msg), "root=") {
		t.Errorf("diagnostic should point to the root= remediation; got: %s", msg)
	}
}

// TestCodeReview_Layer3_PathResolutionPresent pins Layer 3: a successful review
// must carry a `path_resolution` envelope with daemon_cwd, files_resolved_from (the
// absolute paths actually read), and a non-empty agent_hint. Removing the
// envelope (the regressed state) fails this test.
func TestCodeReview_Layer3_PathResolutionPresent(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "review.go")
	if err := os.WriteFile(file, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	companion := filepath.Join(root, "review_test.go")
	if err := os.WriteFile(companion, []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion: %v", err)
	}

	p := newCodeReviewPlugin(t, root, nil)

	for _, async := range []bool{false, true} {
		t.Run(map[bool]string{false: "sync", true: "async"}[async], func(t *testing.T) {
			res, err := codeReview(t, p, map[string]any{
				"code_files": file + "," + companion,
				"async":      async,
				"guidance":   "successful review must carry the path_resolution provenance envelope",
			})
			if err != nil {
				t.Fatalf("code review failed: %v", err)
			}

			var payload map[string]json.RawMessage
			if err := json.Unmarshal(res, &payload); err != nil {
				t.Fatal(err)
			}
			if _, exists := payload["_meta"]; exists {
				t.Fatalf("reserved _meta alias emitted: %s", res)
			}
			var resp struct {
				Meta map[string]any `json:"path_resolution"`
			}
			if err := json.Unmarshal(res, &resp); err != nil {
				t.Fatalf("unmarshal response: %v\nraw: %s", err, res)
			}
			if resp.Meta == nil {
				t.Fatalf("path_resolution envelope missing from successful review response; raw: %s", res)
			}

			// daemon_cwd must be the daemon's effective (frozen) root.
			if got, _ := resp.Meta["daemon_cwd"].(string); got != root {
				t.Errorf("path_resolution.daemon_cwd = %q, want %q", got, root)
			}

			// agent_hint must be a non-empty remediation pointer.
			if hint, _ := resp.Meta["agent_hint"].(string); strings.TrimSpace(hint) == "" {
				t.Error("path_resolution.agent_hint should be a non-empty remediation pointer")
			}

			// files_resolved_from must list the symlink-resolved absolute paths actually
			// read (JSON decodes []string as []any). On macOS t.TempDir() lives under a
			// /var -> /private/var symlink, so we compare against EvalSymlinks output.
			rawResolved, ok := resp.Meta["files_resolved_from"].([]any)
			if !ok {
				t.Fatalf("path_resolution.files_resolved_from = %v (%T), want a JSON array", resp.Meta["files_resolved_from"], resp.Meta["files_resolved_from"])
			}
			resolved := make([]string, 0, len(rawResolved))
			for _, v := range rawResolved {
				s, _ := v.(string)
				resolved = append(resolved, s)
			}
			for _, raw := range []string{file, companion} {
				want, err := filepath.EvalSymlinks(raw)
				if err != nil {
					t.Fatalf("EvalSymlinks(%q): %v", raw, err)
				}
				found := false
				for _, got := range resolved {
					if got == want {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("path_resolution.files_resolved_from missing %q (resolved target actually read); got %v", want, resolved)
				}
			}

		})
	}
}

// TestCodeReview_Layer2_RelativeCodeFilesAnchoredAtRoot pins Layer 2: a
// relative code_files entry IS accepted when an (absolute, allowlist-cleared)
// root is supplied, by anchoring the entry at root — the behavior the Layer 1
// diagnostic advertises as the remediation and that the `code` tool schema
// documents ("root ... resolves relative entries in code_files"). Without this,
// the Layer 1 remediation would point to a fix that does not work.
func TestCodeReview_Layer2_RelativeCodeFilesAnchoredAtRoot(t *testing.T) {
	mainCheckout := t.TempDir()
	worktree := t.TempDir()

	// Clean file (+ companion) living in the worktree, addressed RELATIVELY.
	if err := os.WriteFile(filepath.Join(worktree, "review.go"), []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write worktree file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(worktree, "review_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion: %v", err)
	}

	p := newCodeReviewPlugin(t, mainCheckout, []string{worktree})

	res, err := codeReview(t, p, map[string]any{
		"root":       worktree,                   // absolute, allowlisted
		"code_files": "review.go,review_test.go", // relative — must anchor at root
		"guidance":   "relative code_files anchored at the supplied root",
	})
	if err != nil {
		t.Fatalf("relative code_files with root supplied should be accepted (anchored at root): %v", err)
	}

	var resp struct {
		Status   string         `json:"status"`
		Findings []any          `json:"findings"`
		Meta     map[string]any `json:"path_resolution"`
	}
	if err := json.Unmarshal(res, &resp); err != nil {
		t.Fatalf("unmarshal: %v\nraw: %s", err, res)
	}
	if resp.Status == "" {
		t.Fatalf("expected a review status, got empty; raw: %s", res)
	}
	// The worktree file is clean — any finding would mean the wrong tree was read.
	if len(resp.Findings) != 0 {
		t.Fatalf("clean worktree file produced findings (relative anchored at wrong tree?): %v", resp.Findings)
	}
	// The resolved-from envelope should point inside the worktree, not the
	// daemon's main checkout.
	wantPrefix, _ := filepath.EvalSymlinks(worktree)
	rawResolved, _ := resp.Meta["files_resolved_from"].([]any)
	if len(rawResolved) == 0 {
		t.Fatalf("path_resolution.files_resolved_from empty; raw: %s", res)
	}
	for _, v := range rawResolved {
		got, _ := v.(string)
		if !strings.HasPrefix(got, wantPrefix) {
			t.Errorf("path_resolution.files_resolved_from entry %q not under the worktree %q (relative not anchored at root?)", got, wantPrefix)
		}
	}
}

// TestCodeReview_Layer3_PathResolutionUsesGetwdFallback proves the daemon_cwd
// diagnostic still renders when the plugin has no configured project root
// (unscoped fixtures): it falls back to os.Getwd() rather than emitting an
// empty value, so the envelope remains a useful self-diagnosis aid.
func TestCodeReview_Layer3_PathResolutionUsesGetwdFallback(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "review.go")
	if err := os.WriteFile(file, []byte("package x\n\nfunc Clean() {}\n"), 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "review_test.go"), []byte("package x\n"), 0o600); err != nil {
		t.Fatalf("write companion: %v", err)
	}

	// No project root configured, but reviewRoots allowlists the temp dir so
	// the file clears confinement. daemon_cwd should then be os.Getwd(), not "".
	p, err := weftlocal.New(filepath.Join(t.TempDir(), "weft.db"), weftlocal.WithReviewRoots([]string{root}))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })

	body, _ := json.Marshal(map[string]any{
		"action":     "review",
		"root":       root,
		"code_files": file + "," + filepath.Join(root, "review_test.go"),
		"guidance":   "unscoped plugin still emits a daemon_cwd via Getwd fallback",
	})
	res, err := p.HandleRequest(context.Background(), "code", body)
	if err != nil {
		t.Fatalf("code review failed: %v", err)
	}

	var resp struct {
		Meta map[string]any `json:"path_resolution"`
	}
	if err := json.Unmarshal(res, &resp); err != nil {
		t.Fatalf("unmarshal: %v\nraw: %s", err, res)
	}
	if resp.Meta == nil {
		t.Fatalf("path_resolution missing; raw: %s", res)
	}
	if got, _ := resp.Meta["daemon_cwd"].(string); strings.TrimSpace(got) == "" {
		t.Error("path_resolution.daemon_cwd should fall back to os.Getwd() when no project root is configured, got empty")
	}
}
