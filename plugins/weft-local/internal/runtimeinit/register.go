package runtimeinit

import (
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/provenance"
	"wefthq.dev/weft/plugins/weft-local/reviewadapter"
	"wefthq.dev/weft/plugins/weft-local/reviewstatus"
)

func init() {
	pluginruntime.RegisterGateRegistryInitializer("weft-local", initRuntimeGates)
	pluginruntime.RegisterPreconditionRegistryInitializer("weft-local", initRuntimePreconditions)
	pluginruntime.RegisterLocalGateInitializer("weft-local", initLocalGates)
	pluginruntime.RegisterGateResultDecoder("weft-local", reviewadapter.CommandRuntime{})
	pluginruntime.RegisterActiveGateDecoderID("weft-local")
	provenance.RegisterMetadata(&provenance.ProvenanceMetadata{
		ProducerNames: map[string]struct{}{
			"code_review":         {},
			"code_review_async":   {},
			"plan_review":         {},
			"plan_review_async":   {},
			"design_review":       {},
			"design_review_async": {},
		},
		ReviewKinds: map[string]string{
			"code":    "code",
			"design":  "design",
			"plan":    "plan",
			"release": "release",
		},
	})
	pluginruntime.RegisterDegradedToolNames([]string{
		"projects", "tasks", "releases", "epics", "journeys", "designs", "quest", "code", "knowledge",
	})
	pluginruntime.RegisterReviewStatusForwarderFactory("weft-local", func(cfg pluginruntime.ReviewStatusForwarderConfig) mcp.ReviewStatusForwarder {
		return reviewstatus.NewHTTPReviewStatusFetcher(cfg.APIURL, cfg.TokenFn, cfg.TenantFn)
	})
}
