package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"

	"wefthq.dev/weft/internal/freshness"
)

// EnvDisableStalenessCheck explicitly disables freshness enforcement for development
// sessions (including go run and tests without build provenance). It is not current.
const EnvDisableStalenessCheck = "WEFT_MCP_DISABLE_STALENESS_CHECK"
const stalenessTimeTolerance = 2 * time.Second
const stalenessCacheTTL = 30 * time.Second

// staleBinaryWatcher checks replacement and running-build provenance. The startup
// reference is watcher construction time raised to the initial mtime, not OS birth.
// Only explicit opt-out disables enforcement; missing evidence refuses service.
type staleBinaryWatcher struct {
	path          string
	startTime     time.Time
	enabled       bool
	deps          stalenessDeps
	provenance    binaryProvenance
	executableErr error
	mu            sync.Mutex
	lastCheck     time.Time
	cached        stalenessStatus
}

func newStaleBinaryWatcher() *staleBinaryWatcher {
	return newStaleBinaryWatcherWithDeps(productionStalenessDeps())
}
func newStaleBinaryWatcherForPath(path string) *staleBinaryWatcher {
	d := productionStalenessDeps()
	d.executable = func() (string, error) { return path, nil }
	return newStaleBinaryWatcherWithDeps(d)
}
func newStaleBinaryWatcherWithDeps(d stalenessDeps) *staleBinaryWatcher {
	// Only the exact value "1" disables enforcement. All other values, including
	// "0", "false", "true", and "yes", keep it enabled, matching CLI diagnostics
	// and preventing a mistaken boolean spelling from silently opting out.
	if os.Getenv(EnvDisableStalenessCheck) == "1" {
		slog.Warn("stale-binary guard explicitly disabled", "env", EnvDisableStalenessCheck)
		return &staleBinaryWatcher{}
	}
	w := &staleBinaryWatcher{enabled: true, deps: d, startTime: d.now(), provenance: readBinaryProvenance(d)}
	w.path, w.executableErr = d.executable()
	info, err := d.stat(w.path)
	if w.executableErr == nil && err == nil && info.ModTime().After(w.startTime) {
		w.startTime = info.ModTime()
	}
	w.cached = w.evaluate(info, err)
	w.lastCheck = d.now()
	return w
}

type stalenessStatus struct {
	commonDir, sourceRef                                                     string
	freshness, reason, mode, path, sourceRoot, buildRevision, sourceRevision string
	buildModified                                                            bool
	diskMod, startTime, checkedAt                                            time.Time
}

func (s stalenessStatus) refuses() bool {
	return freshness.State(s.freshness) == freshness.StateStale || freshness.State(s.freshness) == freshness.StateUnverifiable
}
func (w *staleBinaryWatcher) evaluate(info os.FileInfo, err error) stalenessStatus {
	p := w.provenance
	s := stalenessStatus{startTime: w.startTime, checkedAt: w.deps.now(), path: w.path, sourceRoot: p.sourceRoot, buildRevision: p.revision, buildModified: p.modified, mode: string(freshness.ModeSource)}
	if p.distribution {
		s.mode = string(freshness.ModeDistribution)
	}
	// Replacement MUST precede provenance in every mode: running build info still
	// describes the OLD executable and can match HEAD after the path is replaced.
	if err == nil && info != nil {
		s.diskMod = info.ModTime()
		if s.diskMod.Sub(w.startTime) > stalenessTimeTolerance {
			s.freshness = string(freshness.StateStale)
			s.reason = string(freshness.ReasonBinaryRebuiltAfterStart)
			return s
		}
	}
	if w.executableErr != nil || err != nil || info == nil {
		s.freshness = string(freshness.StateUnverifiable)
		s.reason = string(freshness.ReasonExecutableUnavailable)
		return s
	}
	return w.evaluateProvenance(s)
}
func (w *staleBinaryWatcher) status() stalenessStatus {
	if w == nil || !w.enabled {
		return stalenessStatus{freshness: string(freshness.StateDisabled)}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.deps.now()
	if !w.lastCheck.IsZero() && now.Sub(w.lastCheck) < stalenessCacheTTL {
		return w.cached
	}
	info, err := w.deps.stat(w.path)
	w.cached = w.evaluate(info, err)
	w.lastCheck = w.deps.now()
	return w.cached
}

// isStale is a test convenience for both stale and unverifiable refusal.
// Production admission uses the status directly.
func (w *staleBinaryWatcher) isStale() bool { return w.status().refuses() }

func freshnessTimestamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	// timefmt-format-allow: human-readable freshness evidence, not SQLite storage
	return t.Format(time.RFC3339)
}
func stalenessRemedy(s stalenessStatus) string {
	if remedy, ok := stalenessRemedyFor(s, freshness.Reason(s.reason)); ok {
		return remedy
	}
	// Only a reason with no remedy of its own reaches here today:
	// staleness_check_disabled, where enforcement was opted out of and there is
	// nothing to remedy. Every other reason is covered by the exhaustive switch
	// below, and TestStalenessRemedyExhaustiveOverVocabulary fails if one is not.
	return genericStalenessRemedy
}

// genericStalenessRemedy is the intentional fallback for a reason that needs no
// specific remedy. It is deliberately not the default arm of a switch: a switch
// with a default cannot express "every other vocabulary reason has a case", so
// a newly minted reason would silently receive generic advice. This form makes
// a missing case an observable false from stalenessRemedyFor.
const genericStalenessRemedy = "Rebuild with Git provenance or install an affirmatively identified distribution build. Installing a distribution build does not track main: host binaries publish only on v* tags."

// stalenessRemedyFor returns the remedy text for a reason and whether the
// reason is handled. There is NO default arm on purpose: ok is false exactly
// when the reason has no specific remedy, which is what
// TestStalenessRemedyExhaustiveOverVocabulary asserts against the vocabulary.
func stalenessRemedyFor(s stalenessStatus, r freshness.Reason) (string, bool) {
	if s.commonDir != "" {
		switch r {
		case freshness.ReasonSourceRevisionMismatch:
			return fmt.Sprintf("The removed worktree's repository %q differs at %q. Rebuild/update executable %q from a clean checkout before restarting.", s.commonDir, s.sourceRef, s.path), true
		case freshness.ReasonSourceProbeFailed, freshness.ReasonSourceRepositoryInvalid:
			return fmt.Sprintf("Verify Git access, repository identity and recorded branches at %q after removal of %q, or reinstall %q from a clean checkout.", s.commonDir, s.sourceRoot, s.path), true
		}
	}
	switch r {
	case freshness.ReasonBuildProvenanceMissing:
		return "Build provenance is missing: likely built outside a Git checkout, in a linked worktree with a toolchain that does not stamp worktrees (measured with Go 1.24.4), or with -buildvcs=false. Rebuild from a clean committed checkout (including a linked worktree) with make build, or set WEFT_MCP_DISABLE_STALENESS_CHECK=1 for a deliberately unverifiable dev session.", true
	case freshness.ReasonBuildProvenanceConflict:
		return "Build provenance authorities disagree about revision or dirtiness. Rebuild from a clean committed checkout with make build; do not select one conflicting stamp.", true
	case freshness.ReasonBuildProvenanceInvalid:
		return "Build provenance contains malformed or incomplete revision/dirtiness evidence. Rebuild from a clean committed checkout with make build and ensure Git revision and status probes succeed.", true
	case freshness.ReasonBinaryRebuiltAfterStart:
		return "The executable was replaced after startup; restart the daemon to load it.", true
	case freshness.ReasonSourceRevisionMismatch:
		return fmt.Sprintf("Rebuild/update executable %q from source %q before restarting.", s.path, s.sourceRoot), true
	case freshness.ReasonDirtyBuild:
		return "Rebuild from a clean committed tree before restarting.", true
	case freshness.ReasonSourceMissing:
		repo := ""
		if s.commonDir != "" {
			repo = fmt.Sprintf(" at %q", s.commonDir)
		}
		return fmt.Sprintf("Source checkout %q is missing. Removed linked worktrees require a recorded repository%s whose HEAD and recorded branches match the build. Restore the source or run make install from a clean checkout to replace %q. A distribution build does not track main.", s.sourceRoot, repo, s.path), true
	case freshness.ReasonSourceRepositoryInvalid:
		return fmt.Sprintf("Restore the recorded source checkout %q or rebuild from its intended checkout; use a distribution build when source is unavailable.", s.sourceRoot), true
	case freshness.ReasonSourceRootUnknown:
		// sourceRoot is empty BY CONSTRUCTION here, so the shared arm above used to
		// render 'restore the checkout ""' - a path never recorded and not
		// actionable. Name what the operator can actually do instead.
		return "The source root could not be discovered for this build: it is derived from the compiled source location of internal/mcp, which is relative in a -trimpath build or under an unexpected layout, so there is no checkout path to report. Rebuild from a clean committed checkout without -trimpath (make build), install an affirmatively identified distribution build, or set WEFT_MCP_DISABLE_STALENESS_CHECK=1 for a deliberately unverifiable dev session.", true
	case freshness.ReasonSourceProbeFailed:
		return fmt.Sprintf("Restore Git access to %q and retry after the 30s cache expires.", s.sourceRoot), true
	case freshness.ReasonExecutableUnavailable:
		return fmt.Sprintf("Restore access to executable %q and retry after the 30s cache expires.", s.path), true
	}
	return "", false
}
func stalenessHardFailMessage(s stalenessStatus) string {
	return fmt.Sprintf("weft daemon is stale: freshness=%s reason=%s; binary modified %s, watcher started %s. %s Fully exit and relaunch your MCP client to pick up the new build.", s.freshness, s.reason, freshnessTimestamp(s.diskMod), freshnessTimestamp(s.startTime), stalenessRemedy(s))
}
func stalenessHardFailResult(s stalenessStatus) *gomcp.CallToolResult {
	message := stalenessHardFailMessage(s)
	payload := map[string]any{
		"error":            "daemon_stale",
		"message":          message,
		"binary_modtime":   freshnessTimestamp(s.diskMod),
		"daemon_started":   freshnessTimestamp(s.startTime),
		"recovery_action":  stalenessRemedy(s) + " Fully exit and relaunch your MCP client (do not just /mcp reconnect — the daemon process must die and respawn)",
		"freshness":        s.freshness,
		"reason":           s.reason,
		"evaluation_mode":  s.mode,
		"binary_path":      s.path,
		"source_root":      s.sourceRoot,
		"build_revision":   s.buildRevision,
		"source_revision":  s.sourceRevision,
		"build_modified":   s.buildModified,
		"checked_at":       freshnessTimestamp(s.checkedAt),
		"pid":              os.Getpid(),
		"daemon_freshness": daemonFreshnessEnvelope(s, os.Getpid()),
	}
	text := message
	if encoded, err := json.Marshal(payload); err == nil {
		text = string(encoded)
	}
	return &gomcp.CallToolResult{Content: []gomcp.Content{gomcp.TextContent{Type: "text", Text: text}}, IsError: true}
}
func wrapToolHandlerWithStaleBinaryHardFail(tool Tool, next func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error), watcher *staleBinaryWatcher) func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
	return func(ctx context.Context, req gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		// Reuse the admission snapshot after dispatch, even when work crosses the
		// TTL. A second status call could probe again and misdescribe admission.
		s := watcher.status()
		if s.refuses() {
			slog.Warn("MCP tool call refused: daemon binary freshness", "tool", tool.Definition().Name, "freshness", s.freshness, "reason", s.reason)
			return stalenessHardFailResult(s), nil
		}
		result, err := next(ctx, req)
		if err != nil {
			return result, err
		}
		return decorateResultWithDaemonFreshness(result, daemonFreshnessEnvelope(s, os.Getpid())), nil
	}
}
