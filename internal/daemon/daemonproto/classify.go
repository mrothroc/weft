package daemonproto

import (
	coreresult "wefthq.dev/weft/core/result"
)

// Violation-classification protocol method name. Served by the active plugin's
// daemon handler (e.g. an installed plugin's violation-classifier bridge);
// driven by the host's pluginViolationClassifier (core/gate.ViolationClassifier).
//
// Classification is enrichment, not a pipeline gate: the host degrades to an
// empty category on any routing/decode failure rather than failing the worker.
const MethodViolationClassify = "violation_classify"

// ViolationClassifyParams is the violation_classify request. Violation is the
// canonical neutral type core/result.Violation (gate.Violation is an alias for
// it), so the host's in-memory violation marshals directly with no mirror.
type ViolationClassifyParams struct {
	Violation coreresult.Violation `json:"violation"`
}

// ViolationClassifyResult is the violation_classify response. Category is the
// canonical gate category string the plugin assigned (e.g. "security",
// "naming"); an empty Category means the plugin could not classify, which the
// host treats as "unclassified".
type ViolationClassifyResult struct {
	Category string `json:"category"`
}
