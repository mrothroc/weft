// Package acceptance provides a deterministic gate that catches no-op
// completions: an agent that reports a task done while the workspace
// shows no real changes (empty patch), or a workspace whose changes do
// not touch any file path explicitly named in the task's acceptance
// criteria. This closes a silent-success failure mode where existing
// build/test and code-review gates trivially pass on an empty diff.
//
// Scope (MVP, deterministic-only):
//
//   - Reject when the union of (committed-since-base, staged, unstaged,
//     untracked-non-ignored) paths is empty.
//   - Reject when the acceptance criteria text explicitly references
//     repo-relative file paths and the diff touches none of them.
//   - Otherwise allow advancement. Report whether named paths were compared
//     after confirming the diff is nonempty.
//
// The runtime runner can separately evaluate behavioral criteria.
package acceptance

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/gitutil"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/verification"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// AcceptanceInput is the data the AcceptanceCheckGate needs to evaluate
// whether the agent actually produced changes that plausibly satisfy
// the task's acceptance criteria.
type AcceptanceInput struct {
	// Root is the workspace root where the agent produced its work.
	Root string
	// AcceptanceCriteria is the free-text acceptance criteria block from
	// the task description. May be empty.
	AcceptanceCriteria string
	// ResultRef is supplied by the managed producer; never infer its base.
	ResultRef *executor.WorkspaceResultRef
}

// AcceptanceCheckGate is a deterministic gate that rejects empty / no-op
// completions and (best-effort) catches AC-referenced files that were
// never touched.
type AcceptanceCheckGate struct{}

var _ gate.Gate[AcceptanceInput] = (*AcceptanceCheckGate)(nil)

// Name returns the canonical gate identifier.
func (g *AcceptanceCheckGate) Name() string { return "acceptance-check" }

// Check returns findings describing why the gate would reject. An empty
// findings slice means APPROVED.
func (g *AcceptanceCheckGate) Check(ctx context.Context, input AcceptanceInput) ([]gate.Finding, error) {
	evaluation, err := g.Evaluate(ctx, input)
	return evaluation.Findings, err
}

// Evaluation records the diff and path check outcomes.
type Evaluation struct {
	Findings      []gate.Finding
	Skipped       bool // The diff could not be inspected.
	ComparedPaths int
	NoNamedPaths  bool // The diff was nonempty and the AC supplied no path tokens.
}

func (g *AcceptanceCheckGate) Evaluate(ctx context.Context, input AcceptanceInput) (Evaluation, error) {
	if input.Root == "" {
		return Evaluation{}, fmt.Errorf("AcceptanceCheckGate: workspace root is required")
	}

	var touched []string
	var err error
	if input.ResultRef != nil {
		touched, err = CollectIntervalPaths(ctx, input.Root, input.ResultRef.BaseCommit, input.ResultRef.HeadCommit)
	} else {
		touched, err = collectTouchedPaths(ctx, input.Root)
	}
	if err != nil {
		if input.ResultRef != nil {
			return Evaluation{}, fmt.Errorf("managed acceptance diff: %w", err)
		}
		// Fail open with INFO if we cannot determine the diff (e.g. not a
		// git repo). The verification gate is the primary signal; this
		// gate is additive. Emitting INFO documents the inability to
		// check while still letting the workflow proceed.
		//
		// An earlier change (mirroring a prior fix on
		// build_test_gate.go): this branch
		// classifies the failure as `environment` — the agent's code
		// is fine; the executor cannot reach git, the repo is not
		// initialized, or the diff command is otherwise blocked.
		// AUTO_FIX would tell the revision loop to rewrite the code
		// to make the finding go away, which is the wrong remediation
		// for an environment constraint. HUMAN_DECISION routes through
		// gate_runner's resolveKnowledgeBackedFindings path (KB hit →
		// AUTO_FIX with prior resolution; KB miss → ESCALATE), the
		// operator-decides semantic this branch's message text
		// already implies. Code-class branches below (lines ~83, 102,
		// completion_evidence AUTO_FIX) are unchanged: an empty diff
		// or an AC-referenced file that was never touched is a real
		// completion gap the revision loop CAN fix.
		return Evaluation{Skipped: true, Findings: []gate.Finding{{
			Severity:       "INFO",
			Category:       "environment",
			Message:        fmt.Sprintf("acceptance_check: unable to inspect workspace diff (%v); skipping AC verification", err),
			ActionClass:    "HUMAN_DECISION",
			Recommendation: new(""),
		}}}, nil
	}

	// Validated no-change declarations are handled by the runtime prerequisite;
	// this lower-level input carries no declaration and cannot waive an empty interval.
	// With a ResultRef the interval diff is a tree diff, so an empty name list is an empty patch.
	if len(touched) == 0 {
		return Evaluation{Findings: []gate.Finding{{
			Severity:       "CRITICAL",
			Category:       "completion_evidence",
			Message:        "agent reported completion but workspace shows no changes (empty patch)",
			ActionClass:    workflow.ActionAutoFix,
			Recommendation: new(""),
		}}}, nil
	}

	acPaths := extractACFilePaths(input.AcceptanceCriteria)
	if len(acPaths) == 0 {
		return Evaluation{NoNamedPaths: true}, nil
	}

	evaluation := Evaluation{ComparedPaths: len(acPaths)}
	if !pathsIntersect(acPaths, touched) {
		evaluation.Findings = []gate.Finding{{
			Severity: "CRITICAL",
			Category: "completion_evidence",
			Message: fmt.Sprintf(
				"acceptance criteria reference %s but the workspace diff touches no exact named path and no file with a matching bare base name",
				strings.Join(formatNamedReferences(acPaths), ", "),
			),
			ActionClass:    workflow.ActionAutoFix,
			Recommendation: new(""),
		}}
	}

	return evaluation, nil
}

const gitTimeout = 30 * time.Second

// collectTouchedPaths returns the deduplicated, normalized union of
// repo-relative file paths in the workspace's pending change set:
// committed-since-base, staged, unstaged, and untracked-non-ignored.
//
// "Base" is resolved in this order: refs/remotes/origin/HEAD,
// origin/main, then local main. If no base ref is resolvable we still
// return staged+unstaged+untracked changes so a single-commit feature
// branch with no remote tracking still works.
func collectTouchedPaths(ctx context.Context, root string) ([]string, error) {
	if !isGitRepo(ctx, root) {
		return nil, fmt.Errorf("not a git repository")
	}

	paths := make(map[string]struct{})

	if base := resolveBaseRef(ctx, root); base != "" {
		out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--name-only", base+"...HEAD")
		if err == nil {
			collectLines(out, paths)
		}
	}

	if out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--cached", "--name-only"); err == nil {
		collectLines(out, paths)
	}
	if out, err := gitutil.RunGit(ctx, root, gitTimeout, "diff", "--name-only"); err == nil {
		collectLines(out, paths)
	}
	if out, err := gitutil.RunGit(ctx, root, gitTimeout, "ls-files", "--others", "--exclude-standard"); err == nil {
		collectLines(out, paths)
	}

	results := make([]string, 0, len(paths))
	for p := range paths {
		results = append(results, p)
	}
	sort.Strings(results)
	return results, nil
}

func isGitRepo(ctx context.Context, root string) bool {
	_, err := gitutil.RunGit(ctx, root, gitTimeout, "rev-parse", "--git-dir")
	return err == nil
}

func resolveBaseRef(ctx context.Context, root string) string {
	for _, candidate := range []string{
		"refs/remotes/origin/HEAD",
		"refs/remotes/origin/main",
		"refs/heads/main",
	} {
		if _, err := gitutil.RunGit(ctx, root, gitTimeout, "rev-parse", "--verify", "--quiet", candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func collectLines(output string, into map[string]struct{}) {
	for _, line := range strings.Split(output, "\n") {
		p := strings.TrimSpace(line)
		if p == "" {
			continue
		}
		into[filepath.ToSlash(p)] = struct{}{}
	}
}

// extractACFilePaths pulls repo-relative file path tokens out of free
// text. The parsing mechanics live in the canonical SDLC verification
// package (plugins/weft-local/internal/verification, single owner of
// acceptance-criteria parsing post-A7); this wrapper preserves the
// gate-local name its callers and characterization tests pin.
func extractACFilePaths(text string) []string {
	return verification.ExtractACFilePaths(text)
}

func pathsIntersect(needles, haystack []string) bool {
	return verification.PathsIntersect(needles, haystack)
}

// formatNamedReferences labels slash-free tokens as bare file names so a
// finding does not present them as repository-root paths. Slash-containing
// tokens are shown as written; bare names match by base name against diff
// paths under verification.PathsIntersect.
func formatNamedReferences(refs []string) []string {
	out := make([]string, 0, len(refs))
	for _, ref := range refs {
		if strings.ContainsAny(ref, "/\\") {
			out = append(out, ref)
			continue
		}
		out = append(out, fmt.Sprintf("bare file name %q", ref))
	}
	return out
}
