package pluginserver

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// The retry-classification protocol wire contract (retry_classify /
// retry_prompt + the param/result structs) is the shared declaration in
// internal/daemon/daemonproto — imported by these handlers AND the host
// client (internal/cli/daemon_worker_retry_policy_backend.go) so the two
// sides cannot drift. The contract is FROZEN: the cloud SDLC plugin
// implements the same two methods with identical JSON so
// the host worker's neutral RetryPolicyProvider behaves equivalently in both
// modes.
//
// Violation entries are the canonical neutral type core/result.Violation —
// gate.Violation is an alias for it, so the decoded slice feeds the
// workflow.Provider directly with no per-type conversion. The disposition
// labels classification produces (AUTO_FIX/HUMAN_DECISION/ESCALATE) are
// neutral retry-disposition strings, not SDLC enums.

// daemonRetryBackend serves the retry-classification protocol from inside the
// plugin process by delegating to the SDLC workflow.Provider — the same
// classifier the host used to construct in-process via workflow.NewProvider().
// Holding the Provider here (a plugin-internal import, legal in pluginserver)
// is what lets internal/cli stay domain-neutral.
type daemonRetryBackend struct {
	provider *workflow.Provider
}

// RegisterDaemonRetryHandlers wires the retry_classify + retry_prompt handlers
// onto the "daemon" component. Returns the components registered (["daemon"])
// for the InitResponse merge. The plugin argument is accepted for symmetry with
// the other Register* funcs and to keep the door open for store-backed policy;
// the SDLC retry policy itself is stateless, so the Provider is constructed
// directly.
func RegisterDaemonRetryHandlers(r *Registry, _ *weftlocal.Plugin) []string {
	b := &daemonRetryBackend{provider: workflow.NewProvider()}
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodRetryClassify, b.handleRetryClassify)
	r.Register(daemonproto.ComponentDaemon, daemonproto.MethodRetryPrompt, b.handleRetryPrompt)
	return []string{daemonproto.ComponentDaemon}
}

func (b *daemonRetryBackend) handleRetryClassify(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.RetryClassifyParams
	if err := daemonproto.DecodeParams(params, &p, "retry"); err != nil {
		return nil, err
	}
	violations := p.Violations
	annotations := decodeRetryAnnotations(p.Annotations, len(violations))

	labels := b.provider.ClassifyForRetry(violations, annotations)
	shouldEscalate := b.provider.ShouldEscalate(violations, annotations)
	autoFixIdx, escalateIdx := b.provider.PartitionIndices(p.GateName, violations, annotations)

	result := daemonproto.RetryClassifyResult{
		Labels:          labels,
		ShouldEscalate:  shouldEscalate,
		AutoFixIndices:  autoFixIdx,
		EscalateIndices: escalateIdx,
	}
	return daemonproto.MarshalResult(result, "retry")
}

func (b *daemonRetryBackend) handleRetryPrompt(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	var p daemonproto.RetryPromptParams
	if err := daemonproto.DecodeParams(params, &p, "retry"); err != nil {
		return nil, err
	}
	violations := p.Violations
	annotations := decodeRetryAnnotations(p.Annotations, len(violations))

	question, options := b.provider.EscalationPrompt(p.GateName, violations, annotations, p.Fallback)
	return daemonproto.MarshalResult(daemonproto.RetryPromptResult{Question: question, Options: options}, "retry")
}

// decodeRetryAnnotations reconstructs the opaque per-violation policy slice from
// its wire form. Each entry decodes to a map[string]any (the neutral carrier
// PolicyAt already understands via its map-shape branch) or nil for a missing /
// null / unparseable entry. The returned slice is always length n so it stays
// aligned-by-index with violations, matching the parallel-slice invariant the
// provider relies on.
func decodeRetryAnnotations(raw []json.RawMessage, n int) []any {
	if n == 0 {
		return nil
	}
	out := make([]any, n)
	for i := 0; i < n; i++ {
		if i >= len(raw) || len(raw[i]) == 0 || string(raw[i]) == "null" {
			continue // leave nil: no policy attached
		}
		var m map[string]any
		if err := json.Unmarshal(raw[i], &m); err != nil {
			continue // unknown shape: degrade to zero policy
		}
		out[i] = m
	}
	return out
}

// Compile-time assertion that the SDLC Provider satisfies the neutral
// RetryPolicyProvider the host worker expects. (Mirrors the assertion in
// plugins/weft-local/workflow/policy.go; kept here so a change to the bridge's
// expectations fails at build time.)
var _ worker.RetryPolicyProvider = (*workflow.Provider)(nil)
