package weftlocal

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/internal/pathutil"
	"wefthq.dev/weft/internal/provenance"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/internal/codefiles"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewbudget"
)

type codeReviewParams struct {
	TaskID    string `json:"task_id,omitempty"`
	ProjectID string `json:"project_id"`
	ReleaseID string `json:"release_id"`
	Action    string `json:"action"`
	CodeFiles string `json:"code_files"`
	Files     string `json:"files"` // deprecated alias
	Guidance  string `json:"guidance"`
	Focus     string `json:"focus"`
	Root      string `json:"root"`
	BaseRef   string `json:"base_ref"`
	Async     bool   `json:"async,omitempty"`
}

type codeStatusParams struct {
	SessionID string `json:"session_id"`
	Cursor    int    `json:"cursor"`
}

// scopedWouldVetoNotice is the producer-owned sentence an unscoped code review
// carries when a release-scoped review would be refused. The host passes it
// through verbatim (it never re-derives severity policy), so the unscoped
// result cannot read as a pass for input the deploy gate would reject.
const scopedWouldVetoNotice = "A release-scoped review would be refused because HIGH/CRITICAL findings veto scoped approval, regardless of the diagnostic disposition."

func (p *Plugin) registerCodeHandlers() {
	registerHandler(p, "code", "attest", "code_review", p.codeAttest)
	registerHandler(p, "code", "attest_task", "code_review", p.codeAttestTask)
	// code.review: run deterministic local static checks on the provided files.
	registerHandler(p, "code", "review", "code_review", func(ctx context.Context, req codeReviewParams) (HandlerResult, error) {
		if req.TaskID != "" {
			return p.reviewTaskCode(ctx, req)
		}
		if req.ProjectID != "" || req.ReleaseID != "" {
			return p.reviewReleaseCode(ctx, req)
		}
		codeFilesStr := coalesceID(req.CodeFiles, req.Files)

		focus := req.Focus
		if focus == "" {
			focus = "all"
		}

		// Security: code.review reads caller-supplied files and is reachable by an
		// LLM agent over stdio, so an absolute-path requirement alone is not enough
		// (an absolute /etc/passwd would still be read). Confine every path to an
		// effective root: resolve symlinks and reject anything outside it. Fail
		// closed when no root can be resolved.
		//
		// The effective root is the caller-supplied `root` when present (so a
		// review can target a feature-branch worktree that lives OUTSIDE the
		// daemon's frozen-at-startup WEFT_PROJECT_ROOT — without it, branch
		// reviews diff against the wrong tree and emit false-CRITICAL findings),
		// otherwise the configured project root. A supplied `root` is honored
		// only after it clears the review_roots/projectRoot allowlist below, so
		// this never widens reads to an arbitrary location.
		projectRoot := strings.TrimSpace(p.projectRoot)
		callerRoot := strings.TrimSpace(req.Root)

		// effectiveRoot is the caller-facing path used in diagnostics;
		// rootResolved is the canonical (absolute + symlink-resolved) anchor
		// used for ALL confinement checks. They are derived from a SINGLE
		// EvalSymlinks call (inside reviewRootResolvedIfAllowed for the
		// caller-root case) so the path that cleared the allowlist is
		// byte-for-byte the path used
		// to confine code_files — closing the TOCTOU window where a symlinked
		// root could be approved against the allowlist and then swapped to point
		// elsewhere before a second, independent resolution.
		var (
			effectiveRoot string
			rootResolved  string
		)
		if callerRoot != "" {
			// A relative root would silently resolve against the daemon's
			// frozen-at-startup cwd (typically the host checkout, not the
			// caller's worktree), re-opening the stale-tree class on a different
			// parameter. Reject it loudly — same rationale as the absolute-path
			// requirement on code_files.
			if !filepath.IsAbs(callerRoot) {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("root %q: must be an absolute path (a relative root resolves against the daemon's startup directory, not your worktree)", callerRoot)}
			}
			resolved, ok := p.reviewRootResolvedIfAllowed(callerRoot)
			if !ok {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("root %q: not within the project root or the configured review_roots allowlist", callerRoot)}
			}
			effectiveRoot = callerRoot
			rootResolved = resolved
		} else {
			if projectRoot == "" {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: "code review is unavailable: no project root configured (WEFT_PROJECT_ROOT) and no root parameter supplied"}
			}
			// The project root was symlink-resolved once at construction
			// (initReviewRootAllowlist). A resolution failure there is surfaced
			// here rather than re-resolved per request. pathutil.Resolve is
			// fail-closed, so p.projectRootResolveErr != nil means no canonical
			// anchor exists — reject rather than confine to an unverified path.
			if p.projectRootResolveErr != nil {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("resolve review root: %v", p.projectRootResolveErr)}
			}
			effectiveRoot = projectRoot
			rootResolved = p.projectRootResolved
		}

		// Refuse to grade a tree that does not contain the change: the root has
		// cleared the allowlist and been resolved, so it is now safe to ask Git
		// whether HEAD is behind the branch it will be merged into (or the
		// caller's base_ref). A warning means freshness could not be established
		// (no upstream, or not a Git work tree) and is recorded on the result.
		freshnessWarning, freshnessErr := reviewRootFreshness(ctx, effectiveRoot, req.BaseRef)
		if freshnessErr != nil {
			return HandlerResult{}, freshnessErr
		}

		// Cap the cumulative file bytes slurped per request so a single
		// in-root large-file (or many aggregated files) cannot spike the
		// plugin process RSS without bound. The cap math + env resolution
		// live in reviewbudget so the cap mechanics stay shared and testable.
		// Each file is Stat'd BEFORE os.ReadFile so a single oversized artifact
		// is rejected without ever allocating its content into memory.
		budget := reviewbudget.New()

		var codeFiles []codegate.CodeFile
		// resolvedPaths records the absolute paths actually read from disk, for
		// the v7.18 Layer 3 `path_resolution.files_resolved_from` envelope so a calling
		// agent can compare them against its worktree state.
		var resolvedPaths []string
		// code_files parsing is shared with the MCP code tool via
		// codefiles.Parse: it accepts a JSON array of strings (preferred —
		// paths may contain commas) or the legacy comma-separated form,
		// already trimmed with empties dropped.
		for _, path := range codefiles.Parse(codeFilesStr) {
			if !filepath.IsAbs(path) {
				// v7.18 Layer 2 (restored): when the
				// caller supplied an (absolute, allowlist-cleared) `root`, anchor
				// relative entries at it rather than rejecting them. This is the
				// behavior the live `code` tool schema already advertises ("root
				// ... resolves relative entries in code_files") and supersedes the
				// v7.18 `working_dir` parameter. The joined path still flows through
				// the EvalSymlinks + within-root confinement check below, so this
				// never widens reads beyond the approved root.
				if callerRoot != "" {
					path = filepath.Join(effectiveRoot, path)
				} else {
					// v7.18 Layer 1 (restored): a relative entry with NO root would
					// silently resolve against the daemon's frozen-at-startup CWD
					// (typically the host checkout, not the caller's worktree),
					// shipping stale main-checkout bytes to the reviewer — the
					// v7.17 stale-content regression class. Reject with a diagnostic
					// that names the daemon's effective root and the remediation
					// (pass an absolute path, or supply `root`) rather than a bare
					// "must be an absolute path", so an agent in a worktree can
					// self-diagnose the mismatch the first time it surfaces. The
					// check is a contract violation, not a permissions one.
					return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("code_files entry %s", formatDaemonCWDErrorBody(path, p.daemonCWDForError()))}
				}
			}
			resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
			if err != nil {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("reading %s: %v", path, err)}
			}
			if !pathutil.Within(rootResolved, resolved) {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("code_files entry %q: escapes the review root %q", path, effectiveRoot)}
			}
			// Report the caller's cleaned path (not the symlink-resolved one)
			// in diagnostics so findings — and any over-cap error — reference
			// the path the caller passed. `resolved` is used only for the
			// within-root confinement check, the Stat, and the read; e.g. on
			// macOS EvalSymlinks rewrites /tmp -> /private/tmp, which must not
			// leak into finding messages.
			displayPath := filepath.Clean(path)

			// Stat the resolved target BEFORE os.ReadFile so non-regular files
			// are rejected without risking a blocking read, and a single oversized
			// in-root artifact is rejected without allocating its whole content
			// (closing the in-root large-file DoS).
			info, err := os.Stat(resolved)
			if err != nil {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("reading %s: %v", path, err)}
			}
			if !info.Mode().IsRegular() {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("code_files entry %q: only regular files may be reviewed; rejecting non-regular file (directory/FIFO/device/socket)", displayPath)}
			}
			if err := budget.PreCheck(displayPath, info.Size()); err != nil {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
			}

			content, err := os.ReadFile(resolved)
			if err != nil {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("reading %s: %v", path, err)}
			}

			// Commit the actual bytes read + re-check the cap as a guard against
			// TOCTOU growth between Stat and read.
			if err := budget.Add(displayPath, len(content)); err != nil {
				return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
			}

			codeFiles = append(codeFiles, codegate.CodeFile{Path: displayPath, Content: string(content)})
			// Record the symlink-resolved target actually read (not displayPath)
			// so the Layer 3 path_resolution.files_resolved_from envelope reflects the bytes
			// the reviewer saw. These two diverge exactly in the path-resolution
			// cases the envelope exists to diagnose (e.g. a symlinked worktree
			// dir, or a relative entry just joined with root), so the resolved
			// target is the honest "what was read" value for an agent comparing
			// against its worktree.
			resolvedPaths = append(resolvedPaths, resolved)
		}
		if len(codeFiles) == 0 {
			return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: "no valid file paths in code_files"}
		}

		input := codegate.CodeInput{
			Files:    codeFiles,
			Focus:    focus,
			Guidance: req.Guidance,
		}
		findings, checks := codegate.NewStaticGate().CheckWithResults(input)

		score := pluginreview.Score(findings, codegate.CodeDimensions)
		disposition := pluginreview.DeriveDispositionWithPolicy(score, pluginreview.ScoringPolicyFromThreshold(codegate.DefaultThreshold))
		// The unscoped path keeps the weighted-score disposition (it is a local
		// diagnostic, not a scoped verdict), but it must state that a
		// release-scoped approval would be refused on any HIGH/CRITICAL finding.
		// The severity rule is shared with ScopedDisposition so the two cannot
		// drift; this field is the unscoped surface's disclosure of that rule.
		scopedWouldVeto := codegate.WouldVetoScoped(findings)

		// status is the lowercase vocabulary the CLI and tests expect.
		status := strings.ToLower(disposition)
		switch disposition {
		case pluginreview.DispositionApproved:
			status = "approved"
		case pluginreview.DispositionNeedsRevision:
			status = "needs_revision"
		}

		// Build the full source-provenance block so the CLI formatter
		// (internal/cli/review_envelope.go) and fixture comparison work correctly
		// when the plugin JSON is written directly to stdout by pluginproxy.dispatch.
		//
		// The top-level scalar fields (source, provider, mode, trust, review_kind)
		// duplicate fields that are also nested in review_source. This redundancy is
		// intentional: the CLI formatter reads the scalars directly from the top-level
		// object, while cloud consumers read the full review_source struct. Both shapes
		// must be present for behavioral parity with the cloud plugin's code review output.
		sourceInfo := provenance.NormalizeSource("local", "")
		resp := map[string]any{
			"status":            status,
			"disposition":       disposition,
			"findings":          findings,
			"source":            sourceInfo.Source,
			"review_source":     sourceInfo,
			"provider":          sourceInfo.Provider,
			"mode":              sourceInfo.Mode,
			"trust":             sourceInfo.Trust,
			"review_kind":       sourceInfo.ReviewKind,
			"plugin_source":     "weft-local",
			"scoped_would_veto": scopedWouldVeto,
		}
		report := newStructuralReviewReport(checks, codeReviewLimitation, structuralPolicySummary("The declared files", disposition))
		report.Summary += " This result is an unscoped diagnostic."
		if scopedWouldVeto {
			resp["scoped_would_veto_summary"] = scopedWouldVetoNotice
			report.Summary += " " + scopedWouldVetoNotice
		}
		report.addTo(resp)
		// v7.18 Layer 3 (restored): attach a
		// daemon-CWD provenance envelope so a calling agent can self-diagnose a
		// path-resolution mismatch the first time stale findings surface.
		// daemon_cwd is the daemon's effective (frozen-at-startup) root,
		// files_resolved_from is the absolute paths actually read, and
		// agent_hint names the worktree-mismatch failure mode + remediation.
		resp["path_resolution"] = daemonCWDMeta(p.daemonCWDForError(), resolvedPaths)
		if freshnessWarning != "" {
			resp[reviewRootWarningKey] = map[string]any{"status": "warning", "message": freshnessWarning}
		}
		// When the caller opted into --async, return the synchronous result
		// wrapped in the async envelope (fresh session_id + done=true) so the
		// CLI/agent gets the same response shape a cloud review provider emits.
		if req.Async {
			return result(wrapAsyncReview("code_review", resp)), nil
		}
		return result(resp), nil
	}, func(req codeReviewParams) error {
		if req.TaskID != "" {
			return nil
		}
		// code_files with the deprecated `files` alias folded in (base
		// handlers_code.go:40-43 did the same coalesce inline). The dispatch
		// check cannot express this: the schema declares code_files as its own
		// property, so a registry-only required list would refuse the legacy
		// `files` spelling before the handler could fold it. Guidance is
		// enforced by the schema; only the alias needs the handler.
		return requireFields(field("code_files", coalesceID(req.CodeFiles, req.Files)))
	})

	// code.status: the stdio plugin runs reviews synchronously, so an --async
	// review completes immediately and its result is returned inline by the
	// review handler. This returns a well-formed terminal status envelope for
	// the polled session so a caller gets valid JSON rather than an error.
	registerHandler(p, "code", "status", "code_review", func(ctx context.Context, req codeStatusParams) (HandlerResult, error) {
		return result(localReviewStatus(req.SessionID, req.Cursor)), nil
	})
}

// daemonCWDForError returns the daemon's effective project root for use in
// the v7.18 path-resolution diagnostics (Layer 1 error body, Layer 3 path_resolution
// envelope). It prefers the explicitly configured projectRoot — the
// frozen-at-startup value the daemon used to anchor its allowlist — and falls
// back to os.Getwd() when the plugin was constructed without a project root
// (unscoped test fixtures). The fallback is best-effort: if os.Getwd fails
// (rare) it returns "<unknown>" so the message still renders.
func (p *Plugin) daemonCWDForError() string {
	if root := strings.TrimSpace(p.projectRoot); root != "" {
		return root
	}
	if cwd, err := os.Getwd(); err == nil {
		return cwd
	}
	return "<unknown>"
}

// formatDaemonCWDErrorBody returns the diagnostic body (without the leading
// "code_files entry " prefix the caller supplies) for the v7.18 Layer 1
// relative-path rejection. It names the daemon's effective CWD and the
// remediation so an agent in a worktree can self-diagnose: a relative path
// resolves against the daemon's CWD, not the agent's worktree.
//
// In the current architecture the relative-path resolution anchor is the
// `root` parameter (the live code tool schema documents `root` as resolving
// relative entries in code_files), which superseded the v7.18 `working_dir`
// parameter — the remediation points there.
func formatDaemonCWDErrorBody(value, daemonCWD string) string {
	return fmt.Sprintf(
		"%q: must be an absolute path (got relative). "+
			"The MCP daemon's CWD is %q; relative paths resolve there, not in your agent's worktree. "+
			"Pass an absolute path (or set root=<absolute-worktree-dir> to anchor relative entries at your worktree).",
		value, daemonCWD,
	)
}

// daemonCWDMeta builds the v7.18 Layer 3 `path_resolution` provenance block: the
// daemon's frozen-at-startup root (daemon_cwd), the absolute paths actually
// read (files_resolved_from), and a remediation pointer (agent_hint) that
// names the worktree-mismatch failure mode so an agent reading contradictory
// findings can self-diagnose the first time it surfaces. resolvedPaths is
// normalized to a non-nil slice so the key always serializes as a JSON array.
func daemonCWDMeta(daemonCWD string, resolvedPaths []string) map[string]any {
	if resolvedPaths == nil {
		resolvedPaths = []string{}
	}
	return map[string]any{
		"daemon_cwd":          daemonCWD,
		"files_resolved_from": resolvedPaths,
		"agent_hint": "If these absolute paths do not match your worktree, the MCP daemon was launched from a different checkout. " +
			"Restart from your worktree, or pass absolute worktree paths in code_files (or set root=<absolute-worktree-dir>).",
	}
}

// reviewRootResolvedIfAllowed resolves a caller-supplied code-review root and
// reports whether it clears the allowlist. The root is permitted when its
// canonical (absolute + symlink-resolved) form equals, or is nested under, the
// project root OR one of the configured review_roots entries.
//
// The allowlist roots (projectRoot + review_roots) are the TRUSTED, operator-
// configured boundary; they are symlink-resolved ONCE at construction
// (initReviewRootAllowlist) and consumed here as the cached canonical forms
// p.projectRootResolved / p.reviewRootsResolved, rather than being re-resolved
// on every request. Freezing the boundary at startup is also safer than
// per-request re-resolution: an allowlist symlink repointed at runtime cannot
// widen the admitted set.
//
// CRITICAL: the UNTRUSTED candidate is still resolved FRESH per request, and
// the returned string is that SINGLE canonical resolution. Callers MUST use
// this exact value as the confinement anchor for code_files rather than
// re-resolving the raw candidate — re-resolving opens a TOCTOU window where a
// symlinked root approved here could be swapped to point elsewhere before a
// second resolution. Caching the trusted allowlist side leaves this per-request
// confinement unchanged. ok==false means rejected (also returned when the
// candidate cannot be symlink-resolved, e.g. it does not exist — fail closed).
//
// When neither a project root nor any review_roots entry resolved at init, no
// caller-supplied root is permitted (ok==false) — the handler then falls back
// to its project-root-only confinement, preserving the pre-fix posture.
//
// A candidate that is not lexically within any allowlist root is also admitted
// when it is a linked git worktree of an allowlisted repository (shared
// git-common-dir); see the worktree-admission branch below. The full resolution
// rule is documented in docs/architecture/code-review-root-allowlist.md.
func (p *Plugin) reviewRootResolvedIfAllowed(candidate string) (string, bool) {
	candidateResolved, err := pathutil.Resolve(candidate)
	if err != nil {
		return "", false
	}
	if p.projectRootResolved != "" && pathutil.Within(p.projectRootResolved, candidateResolved) {
		return candidateResolved, true
	}
	for _, r := range p.reviewRootsResolved {
		if pathutil.Within(r, candidateResolved) {
			return candidateResolved, true
		}
	}
	// Worktree admission: a candidate that is NOT lexically within any
	// allowlisted root is still admitted when it is a linked git worktree of an
	// allowlisted repository — i.e. it shares that repo's git-common-dir. A
	// worktree lives OUTSIDE the primary checkout's tree (…/weft-wt/<name> for a
	// checkout at …/weft), which is precisely why the Within checks above miss
	// it, yet it is the SAME repository, so reviewing it is in-scope. Matching
	// on the shared git-common-dir keeps the containment guarantee: an unrelated
	// tree (a different repo, or a non-repo path) has a different — or no —
	// common-dir and is still rejected. The confinement anchor stays
	// candidateResolved (the worktree), so reads never widen to the whole repo.
	//
	// The trusted side (allowlistGitCommonDirs) is frozen at construction; only
	// the UNTRUSTED candidate is probed per request, and its git-common-dir is
	// canonicalized before comparison so the equality is symlink-stable.
	if len(p.allowlistGitCommonDirs) > 0 {
		if candidateCommonDir, ok := gitCommonDirResolved(candidateResolved); ok {
			for _, allowed := range p.allowlistGitCommonDirs {
				if candidateCommonDir == allowed {
					return candidateResolved, true
				}
			}
		}
	}
	return "", false
}

// gitCommonDirLookupTimeout limits optional repository identity enrichment inside
// the fixed ten-second init response window. Three seconds leaves headroom for
// a loaded host and the remaining init phases. Startup shares this budget across
// all roots; exhaustion removes implicit access and must not relax authorization.
const gitCommonDirLookupTimeout = 3 * time.Second

// gitCommonDirWaitDelay also bounds Output when a descendant retains a pipe after
// cancellation or direct-child exit. Git plumbing output is small; do not let an
// inherited descriptor consume the remaining handshake window.
const gitCommonDirWaitDelay = 100 * time.Millisecond

// elapsed_ms measures the applicable budget, shared across roots during startup.
func warnGitCommonDir(err error, root string, started time.Time, scope string) {
	if errors.Is(err, context.DeadlineExceeded) {
		slog.Warn("git common-directory lookup timed out", "operation", "git_common_dir_lookup", "root", root, "elapsed_ms", time.Since(started).Seconds()*1000, "elapsed_scope", scope, "timeout", gitCommonDirLookupTimeout, "reason", "deadline_exceeded", "decision", "common_dir_unavailable")
	} else if errors.Is(err, exec.ErrWaitDelay) {
		slog.Warn("git common-directory lookup pipe wait expired", "operation", "git_common_dir_lookup", "root", root, "elapsed_ms", time.Since(started).Seconds()*1000, "elapsed_scope", scope, "wait_delay", gitCommonDirWaitDelay, "reason", "pipe_wait_expired", "decision", "common_dir_unavailable")
	}
}

// gitCommonDirResolved returns the canonical (absolute + symlink-resolved)
// git-common-dir of the repository that owns dir, or ("", false) when dir is not
// inside a git repository (or git is unavailable). For a linked worktree this is
// the SHARED .git directory of the primary checkout, so a worktree and its
// primary checkout return the SAME value — the equality that admits a worktree
// of an allowlisted repo.
//
// dir MUST already be absolute + symlink-resolved. `git -C <dir> rev-parse
// --git-common-dir` prints a path relative to dir when the common dir is inside
// dir (the primary-checkout case) and an absolute path for a linked worktree; we
// normalize both to an absolute path, then symlink-resolve it so the comparison
// against the frozen allowlist common-dirs is byte-stable. Fail-closed: any git
// error, empty output, or unresolvable result yields ("", false).
func gitCommonDirResolved(dir string) (string, bool) {
	started := time.Now()
	commonDir, err := gitCommonDirWithContext(context.Background(), dir)
	if err != nil {
		warnGitCommonDir(err, dir, started, "lookup")
		return "", false
	}
	return commonDir, true
}

func gitCommonDirWithContext(parent context.Context, dir string) (string, error) {
	ctx, cancel := context.WithTimeout(parent, gitCommonDirLookupTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--git-common-dir")
	cmd.WaitDelay = gitCommonDirWaitDelay
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", err
	}
	commonDir := strings.TrimSpace(string(out))
	if commonDir == "" {
		return "", errors.New("empty git common directory")
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dir, commonDir)
	}
	resolved, err := pathutil.Resolve(commonDir)
	if err != nil {
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return resolved, nil
}
