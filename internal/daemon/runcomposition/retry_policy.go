package runcomposition

import (
	"encoding/json"
	"log/slog"
	"slices"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/redaction"
)

// RetryPolicy selects the active daemon provider's policy for both placements.
func RetryPolicy(router *plugin.ComponentRouter) worker.RetryPolicyProvider {
	if router != nil && router.HasDaemonProvider() {
		slog.Info("retry policy provider initialized", "source", "daemon-plugin-protocol")
		return NewPluginRetryPolicyBackend(router)
	}
	slog.Warn("no daemon plugin provider; using permissive default retry policy",
		"effect", "every gate violation auto-fix; never escalate")
	return worker.DefaultRetryPolicyProvider()
}

// pluginRetryPolicyBackend implements core/worker.RetryPolicyProvider by
// routing to the plugin's daemon.retry_* handlers.
type pluginRetryPolicyBackend struct {
	router DaemonRouter
}

// NewPluginRetryPolicyBackend builds a protocol-backed retry policy provider
// over the given daemon router.
func NewPluginRetryPolicyBackend(router DaemonRouter) worker.RetryPolicyProvider {
	return &pluginRetryPolicyBackend{router: router}
}

var _ worker.RetryPolicyProvider = (*pluginRetryPolicyBackend)(nil)

// ClassifyForRetry returns the per-violation disposition labels from the
// plugin. On any routing/decode failure it degrades to empty labels (treated as
// AUTO_FIX downstream), preserving forward progress rather than bricking the
// revision loop.
func (b *pluginRetryPolicyBackend) ClassifyForRetry(violations []gate.Violation, annotations []any) []string {
	if len(violations) == 0 {
		return nil
	}
	res, err := b.classify("", violations, annotations)
	if err != nil {
		return make([]string, len(violations))
	}
	if len(res.Labels) != len(violations) {
		// Defensive: keep alignment even if the plugin returned a short slice.
		out := make([]string, len(violations))
		copy(out, res.Labels)
		return out
	}
	return res.Labels
}

// ShouldEscalate reports whether any violation routes to human review.
func (b *pluginRetryPolicyBackend) ShouldEscalate(violations []gate.Violation, annotations []any) bool {
	if len(violations) == 0 {
		return false
	}
	res, err := b.classify("", violations, annotations)
	if err != nil {
		return false
	}
	return res.ShouldEscalate
}

// Partition splits violations into auto-fix vs escalate groups using the
// plugin-returned index lists, slicing the host's OWN in-memory violations and
// annotations so the host never interprets annotation content. A
// routing/decode failure degrades to "everything auto-fix", matching the
// default provider's permissive baseline.
func (b *pluginRetryPolicyBackend) Partition(gateName string, violations []gate.Violation, annotations []any) (autoFix []gate.Violation, autoFixAnnotations []any, escalate []gate.Violation, escalateAnnotations []any) {
	if len(violations) == 0 {
		return nil, nil, nil, nil
	}
	res, err := b.classify(gateName, violations, annotations)
	if err != nil {
		// Degrade: copy everything into the auto-fix group with aligned annotations.
		autoFix = append(autoFix, violations...)
		autoFixAnnotations = selectAnnotations(annotations, sequentialIndices(len(violations)))
		return autoFix, autoFixAnnotations, nil, nil
	}
	autoFix = selectViolations(violations, res.AutoFixIndices)
	autoFixAnnotations = selectAnnotations(annotations, res.AutoFixIndices)
	escalate = selectViolations(violations, res.EscalateIndices)
	escalateAnnotations = selectAnnotations(annotations, res.EscalateIndices)
	return autoFix, autoFixAnnotations, escalate, escalateAnnotations
}

// EscalationPrompt returns the human-facing question and options from the
// plugin. ("", nil) on failure lets the caller fall back to its built-in
// default (matching the RetryPolicyProvider contract).
func (b *pluginRetryPolicyBackend) EscalationPrompt(gateName string, violations []gate.Violation, annotations []any, fallback string) (string, []string) {
	params := daemonproto.RetryPromptParams{
		GateName:    gateName,
		Violations:  retryFindings(violations),
		Annotations: encodeRetryAnnotations(annotations, len(violations)),
		Fallback:    fallback,
	}
	var res daemonproto.RetryPromptResult
	if err := route(b.router, daemonproto.MethodRetryPrompt, params, &res); err != nil {
		return "", nil
	}
	return res.Question, res.Options
}

func retryFindings(vs []gate.Violation) []gate.Violation {
	safe := slices.Clone(vs)
	for i := range safe {
		safe[i].Description = redaction.SanitizeDiagnostic(safe[i].Description)
		safe[i].Type = redaction.SanitizeDiagnostic(safe[i].Type)
	}
	return safe
}

// classify issues a single daemon.retry_classify round-trip. ClassifyForRetry,
// ShouldEscalate, and Partition all derive from this one response.
func (b *pluginRetryPolicyBackend) classify(gateName string, violations []gate.Violation, annotations []any) (daemonproto.RetryClassifyResult, error) {
	params := daemonproto.RetryClassifyParams{
		GateName:    gateName,
		Violations:  retryFindings(violations),
		Annotations: encodeRetryAnnotations(annotations, len(violations)),
	}
	var res daemonproto.RetryClassifyResult
	if err := route(b.router, daemonproto.MethodRetryClassify, params, &res); err != nil {
		return daemonproto.RetryClassifyResult{}, err
	}
	return res, nil
}

// encodeRetryAnnotations marshals the opaque per-violation policy slice to its
// wire form. The host does NOT know the annotation schema; it json.Marshals
// whatever the gate attached. nil / unmarshalable entries become JSON null so
// alignment is preserved. The returned slice is always length n.
func encodeRetryAnnotations(annotations []any, n int) []json.RawMessage {
	if n == 0 {
		return nil
	}
	out := make([]json.RawMessage, n)
	for i := 0; i < n; i++ {
		if i >= len(annotations) || annotations[i] == nil {
			out[i] = json.RawMessage("null")
			continue
		}
		raw, err := json.Marshal(annotations[i])
		if err != nil {
			out[i] = json.RawMessage("null")
			continue
		}
		out[i] = raw
	}
	return out
}

// selectViolations returns the elements of base at the given indices.
// Out-of-range indices are skipped defensively.
func selectViolations(base []gate.Violation, indices []int) []gate.Violation {
	if len(indices) == 0 {
		return nil
	}
	out := make([]gate.Violation, 0, len(indices))
	for _, i := range indices {
		if i >= 0 && i < len(base) {
			out = append(out, base[i])
		}
	}
	return out
}

// selectAnnotations returns the elements of base at the given indices, aligned
// with selectViolations. A nil base yields a length-matched nil-filled slice so
// the parallel-slice invariant holds.
func selectAnnotations(base []any, indices []int) []any {
	if len(indices) == 0 {
		return nil
	}
	out := make([]any, 0, len(indices))
	for _, i := range indices {
		if i >= 0 && i < len(base) {
			out = append(out, base[i])
		} else {
			out = append(out, nil)
		}
	}
	return out
}

func sequentialIndices(n int) []int {
	if n <= 0 {
		return nil
	}
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}
