package acceptance

import (
	"context"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/gitutil"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/verification"
)

// StochasticInput is the bundle of context the stochastic LLM-based AC
// verifier needs to grade behavioral acceptance criteria against the
// workspace diff. The runner builds it after the deterministic gate
// approves, gathering the diff summary and touched paths from git.
type StochasticInput struct {
	// Root is the workspace root directory.
	Root string
	// AcceptanceCriteria is the free-text AC block from the task.
	AcceptanceCriteria string
	// DiffSummary is a compact textual summary of the workspace diff
	// (e.g. `git diff --stat`-shaped content, plus a small `--unified`
	// excerpt). It is bounded in size by the caller so the LLM prompt
	// stays well under a model context limit.
	DiffSummary string
	// TouchedPaths is the deduplicated, slash-normalized list of files
	// the diff touches. Same content collectTouchedPaths produces.
	TouchedPaths []string
	// TaskID and TaskTitle provide minimal task identity context so the
	// LLM and the cloud-side provider can correlate logs.
	TaskID    string
	TaskTitle string
}

// Usage captures best-effort token telemetry returned by the
// underlying review-service. An earlier refactor collapsed
// this from a parallel-mirror struct to a type alias for the canonical
// plugins/weft-local/internal/review.Usage so the three formerly-
// independent Usage shapes (cloud SSEUsagePayload, review.Usage,
// acceptance.Usage) now reduce to two — the cloud-side wire shape
// (SSEUsagePayload, lint-registry-canonical for cross-service
// dedup) and the weft-side canonical (review.Usage, used by gates and
// the SQLite findings_json + core/result.Result.Details payloads).
//
// The previous parallel-struct form had no json tags and a different
// field order; using the type-alias form makes acceptance code use the
// review.Usage shape (json-tagged) directly — a single source of truth
// across the three call sites (runtimegates.StochasticACVerifier, the
// fakeVerifier test double, and any future Verifier implementation).
//
// The lint-wire-payload-shape registry already names
// internalreview.Usage as the canonical for the ReviewUsage payload
// family (see tools/lint-wire-payload-shape/registry.go); this alias
// makes the canonical assertion structural rather than nominal.
type Usage = gate.Usage

// Verifier is the stochastic LLM-based AC verifier abstraction. It
// returns gate.Findings (NEEDS_REVISION fires if any blocking finding
// is present) plus an optional Usage block for telemetry. A non-nil
// error indicates a transport/protocol failure; in that case the runner
// fails open with an INFO finding so the workflow is not wedged.
type Verifier interface {
	Verify(ctx context.Context, input StochasticInput) ([]gate.Finding, *Usage, error)
}

// HasBehavioralPhrase reports whether the AC text contains at least one
// behavioral phrase that the deterministic file-name check cannot
// evaluate. Empty/whitespace text returns false.
//
// The phrase-detection mechanics (behavioralRegex) live in the canonical
// SDLC verification package (plugins/weft-local/internal/verification,
// single owner of acceptance-criteria parsing post-A7); this wrapper
// preserves the gate-facing name pinned by the cost-guard callers and
// characterization tests.
func HasBehavioralPhrase(ac string) bool {
	return verification.HasBehavioralPhrase(ac)
}

// ShouldRunStochastic decides whether the stochastic verifier should be
// invoked for this task, AFTER the deterministic gate has approved.
//
// The trigger conditions are intentionally restrictive (this is the
// cost guard): the verifier runs only when
//
//   - AC text is non-empty,
//   - the diff is non-empty (touchedPaths has at least one entry),
//   - the deterministic gate's file-name signal is weak — either the
//     AC names no file paths at all, OR it names some but none match
//     the diff (in which case the deterministic gate already
//     rejected, so we never get here; defensive),
//   - AND the AC contains at least one behavioral phrase.
//
// When acFilePaths is empty AND HasBehavioralPhrase(ac) is true, the
// AC is "behavior-only" — the canonical case the LLM verifier exists
// to evaluate. When acFilePaths overlaps touched files, the
// deterministic gate already had a strong signal; we skip the LLM.
func ShouldRunStochastic(ac string, acFilePaths, touchedPaths []string) bool {
	if strings.TrimSpace(ac) == "" {
		return false
	}
	if len(touchedPaths) == 0 {
		return false
	}
	if !HasBehavioralPhrase(ac) {
		return false
	}
	// If AC names file paths AND they overlap touched files, the
	// deterministic signal was strong — skip the LLM.
	if len(acFilePaths) > 0 && pathsIntersect(acFilePaths, touchedPaths) {
		return false
	}
	return true
}

// ExtractACFilePaths is the exported form of extractACFilePaths so
// callers outside this package (specifically the gate runner) can
// classify the deterministic signal as strong or weak before deciding
// whether to invoke the stochastic verifier.
func ExtractACFilePaths(text string) []string { return extractACFilePaths(text) }

// CollectTouchedPaths is the exported form of collectTouchedPaths so
// the gate runner can pass the same deduped/normalized slice into the
// StochasticInput it builds for the verifier. Returning the same data
// the deterministic gate already uses keeps the two paths in sync.
func CollectTouchedPaths(ctx context.Context, root string) ([]string, error) {
	return collectTouchedPaths(ctx, root)
}

// maxDiffSummaryBytes bounds the size of the diff blob we send to the
// LLM so a single huge change set cannot blow out a model's context
// window or the per-task token budget. The prompt structure asks the
// LLM to reason about *behavior*, not byte-level minutiae, so a stat
// summary plus a truncated unified-diff excerpt is sufficient.
const maxDiffSummaryBytes = 32 * 1024 // 32 KB.

// BuildDiffSummary returns a compact textual summary of the workspace
// diff suitable for inclusion in a stochastic-verifier prompt. The
// summary is the union of `git diff --stat` against the resolved base
// ref (when available) plus a truncated unified-diff excerpt for
// staged + unstaged changes. Output is hard-bounded by
// maxDiffSummaryBytes so the prompt stays within model context limits.
//
// On error this returns the partial buffer accumulated so far plus the
// error; callers (the gate runner) treat any error as "no signal" and
// fail open with an INFO finding rather than wedging the workflow.
func BuildDiffSummary(ctx context.Context, root string) (string, error) {
	if !isGitRepo(ctx, root) {
		return "", nil
	}

	var b strings.Builder
	appendCapped := func(label, body string) {
		if body == "" {
			return
		}
		if b.Len() >= maxDiffSummaryBytes {
			return
		}
		b.WriteString("--- ")
		b.WriteString(label)
		b.WriteString(" ---\n")
		remaining := maxDiffSummaryBytes - b.Len()
		if remaining <= 0 {
			return
		}
		if len(body) > remaining {
			b.WriteString(body[:remaining])
			b.WriteString("\n[...truncated...]\n")
			return
		}
		b.WriteString(body)
		if !strings.HasSuffix(body, "\n") {
			b.WriteByte('\n')
		}
	}

	if base := resolveBaseRef(ctx, root); base != "" {
		if out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--stat", base+"...HEAD"); err == nil {
			appendCapped("commits since base ("+base+") --stat", out)
		}
	}
	if out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--cached", "--stat"); err == nil {
		appendCapped("staged --stat", out)
	}
	if out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--stat"); err == nil {
		appendCapped("unstaged --stat", out)
	}
	// Unified excerpt of staged+unstaged so the LLM has actual code
	// context, not just file names. We deliberately omit the base-ref
	// patch — its file list is already covered by the stat summary, and
	// the patch body can be enormous on long-running branches.
	if out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--cached", "-U2"); err == nil {
		appendCapped("staged --unified=2", out)
	}
	if out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "-U2"); err == nil {
		appendCapped("unstaged --unified=2", out)
	}
	return b.String(), nil
}
