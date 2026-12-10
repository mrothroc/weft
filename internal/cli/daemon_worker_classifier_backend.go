package cli

import (
	"context"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

// This file is the host-side, DOMAIN-NEUTRAL violation classifier. It
// implements core/gate.ViolationClassifier by routing each violation to the
// active plugin over the daemon.* stdio protocol (daemon.violation_classify).
// It imports only core/gate, internal/daemon/daemonproto and the stdlib — NO
// plugins/weft-local. This lets the daemon worker enrich gate-evaluation
// records with canonical violation categories without core knowing HOW they are
// derived (the cloud plugin uses Gemini; a local plugin could use anything).
//
// Classification is enrichment, not a pipeline gate: per the
// ViolationClassifier contract, any routing/decode failure degrades to
// (CategoryUnclassified, nil) so a classifier outage never blocks the worker.

// pluginViolationClassifier implements core/gate.ViolationClassifier by routing
// to the plugin's daemon.violation_classify handler.
type pluginViolationClassifier struct {
	router DaemonRouter
}

// NewPluginViolationClassifier builds a protocol-backed violation classifier
// over the given daemon router.
func NewPluginViolationClassifier(router DaemonRouter) gate.ViolationClassifier {
	return &pluginViolationClassifier{router: router}
}

var _ gate.ViolationClassifier = (*pluginViolationClassifier)(nil)

// Classify routes a single violation to the plugin and maps the returned
// category string onto a canonical gate.ViolationCategory. An empty or
// unrecognized category, or any routing/decode failure, yields
// CategoryUnclassified with a nil error (enrichment must never fail the
// pipeline).
func (c *pluginViolationClassifier) Classify(ctx context.Context, violation gate.Violation) (gate.ViolationCategory, error) {
	params := daemonproto.ViolationClassifyParams{Violation: violation}
	var res daemonproto.ViolationClassifyResult
	if err := routeDaemonBackend(c.router, "classify", daemonproto.MethodViolationClassify, params, &res); err != nil {
		return gate.CategoryUnclassified, nil
	}
	cat := gate.ViolationCategory(res.Category)
	if cat == "" || !gate.ValidCategory(cat) {
		return gate.CategoryUnclassified, nil
	}
	return cat, nil
}
