package daemonproto

// Engine-metrics protocol method name. Served by the active plugin's daemon
// handler (e.g. an installed plugin's metrics querier, which proxies the remote
// daemon provider's /metrics/omega endpoint); driven by the host's pluginOmegaQuerier
// (core/worker.OmegaQuerier) and the MCP daemon `metrics` action.
//
// The plugin returns the raw remote-provider omega JSON: an object keyed by engine (or
// engine:model) name whose values carry omega/stable/sample_size/pairs/gates.
// The host decodes only the fields a given caller needs.
const MethodMetrics = "metrics"

// MetricsParams is the metrics request. Since is an optional RFC3339 timestamp
// or relative duration ("24h", "7d") bounding the evaluations the plugin
// aggregates; an empty value lets the plugin apply its own default window.
type MetricsParams struct {
	Since string `json:"since,omitempty"`
}
