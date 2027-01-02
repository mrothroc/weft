// Package readiness proves owner-reported deliveries against a freshly
// observed default branch. It neither admits nor provisions a run.
package readiness

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type Verdict string

const (
	Ready               Verdict = "ready"
	WaitingForMerge     Verdict = "waiting_for_merge"
	IntegrationUnproven Verdict = "integration_unproven"
)

// Only Ready supplies a proof. Its StartCommit is the dispatch pin.
type Result struct {
	Verdict Verdict
	Proof   *daemonproto.ReconcileIntegration
	Blocker entity.Ref
	Reason  string
}

// RunGuard excludes starts on the canonical clone until Release. Drained
// requires positive evidence for all runs, including manual and recovered
// runs. An expired lease or an empty list of findings is insufficient.
type RunGuard struct {
	Clone   string
	Drained bool
	Release func() error
}

type Probe struct {
	// Trusted upstream locator and absolute paths of its private bare mirror
	// and enrolled checkout. The checkout's origin must identify the mirror.
	Upstream, Mirror, Clone string
	AcquireRunGuard         func(context.Context, string) (RunGuard, error)
	run                     func(context.Context, execproc.Spec) execproc.Result
}

func unproven(reason string) Result { return Result{Verdict: IntegrationUnproven, Reason: reason} }

// Check binds the raw owner reply to the original observation, before the
// caller derives an admission revision. Each call refreshes even for [].
func (p Probe) Check(ctx context.Context, expected daemonproto.ReconcilePrerequisitesParams, raw json.RawMessage) Result {
	data, err := json.Marshal(expected)
	if err != nil {
		return unproven("inquiry")
	}
	if decoded, e := daemonproto.DecodeReconcilePrerequisitesParams(data); e != nil || decoded != expected {
		return unproven("inquiry")
	}
	evidence, err := daemonproto.DecodeReconcilePrerequisitesResult(raw, expected)
	if err != nil {
		return unproven("evidence")
	}
	for _, entry := range evidence.Prerequisites {
		if entry.Missing {
			return Result{Verdict: IntegrationUnproven, Reason: "missing", Blocker: entry.Subject}
		}
	}
	if p.AcquireRunGuard == nil || ctx.Err() != nil {
		return unproven("guard")
	}
	binary, err := exec.LookPath("git")
	if err != nil || !filepath.IsAbs(binary) {
		return unproven("git")
	}
	if p.run == nil {
		p.run = execproc.Run
	}
	g := repositoryPair{Probe: p, ctx: ctx, binary: binary}
	if !g.resolve() {
		return unproven("repositories")
	}
	tip, err := g.refresh()
	if err != nil {
		return unproven("refresh")
	}
	if !g.agree(tip) {
		return unproven("agreement")
	}
	return g.prove(tip, evidence)
}

func (g repositoryPair) prove(tip string, e daemonproto.ReconcilePrerequisitesResult) Result {
	ids := []string{tip}
	for _, entry := range e.Prerequisites {
		if len(entry.DeliveredCommit) != len(tip) {
			return unproven("object_format")
		}
		ids = append(ids, entry.DeliveredCommit)
	}
	if !g.complete(g.Mirror, ids[:1]) || !g.complete(g.Clone, ids) {
		return unproven("history")
	}
	var blocker entity.Ref
	for _, entry := range e.Prerequisites {
		r := g.command(g.Clone, "", "merge-base", "--is-ancestor", entry.DeliveredCommit, tip)
		if !cleanOutput(r) || r.Stdout != "" || r.Stderr != "" {
			return unproven("ancestry")
		}
		switch {
		case r.Class == execproc.Success && r.Err == nil && r.ExitCode == 0:
		case r.Class == execproc.ExitError && r.ExitCode == 1:
			if blocker.ID == "" {
				blocker = entry.Subject
			}
		default:
			return unproven("ancestry")
		}
	}
	if !g.agree(tip) || g.ctx.Err() != nil {
		return unproven("agreement")
	}
	if blocker.ID != "" {
		return Result{Verdict: WaitingForMerge, Blocker: blocker}
	}
	return Result{Verdict: Ready, Proof: &daemonproto.ReconcileIntegration{Subject: e.Subject, StartCommit: tip, Prerequisites: e.Prerequisites}}
}

// Check exact object types (no tag peeling) and walk every parent, even
// when --is-ancestor could stop immediately on an equal head.
func (g repositoryPair) complete(dir string, ids []string) bool {
	input := strings.Join(ids, "\n") + "\n"
	r := g.command(dir, input, "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if !success(r) || r.Stdout != strings.Join(ids, " commit\n")+" commit\n" {
		return false
	}
	return success(g.command(dir, input, "rev-list", "--objects", "--quiet", "--missing=error", "--stdin"))
}
