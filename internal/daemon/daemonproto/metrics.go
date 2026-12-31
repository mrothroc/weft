package daemonproto

import (
	"encoding/json"
	"errors"
	"strings"
)

// MethodMetrics returns an engine-keyed map. Providers declaring
// CapabilityScopedOmega accept exact selectors and return OmegaScore values.
// Older providers may also use engine:model keys.
const MethodMetrics = "metrics"

// MetricsParams is the metrics request. Since is an optional RFC3339 timestamp
// or relative duration ("24h", "7d") bounding the evaluations the plugin
// aggregates; an empty value lets the plugin apply its own default window.
type MetricsParams struct {
	ProjectID string `json:"project_id,omitempty"`
	Engine    string `json:"engine,omitempty"`
	Model     string `json:"model,omitempty"`
	GateName  string `json:"gate_name,omitempty"`
	Since     string `json:"since,omitempty"`
}

// CapabilityScopedOmega declares exact selector support and task_get scope resolution.
const CapabilityScopedOmega = "daemon:omega-by-model-gate-v1"

// OmegaScore is one engine entry. A nil rate means no first attempts.
type OmegaScore struct {
	ProjectID            string   `json:"project_id,omitempty"`
	Model                string   `json:"model,omitempty"`
	GateName             string   `json:"gate_name,omitempty"`
	Omega                float64  `json:"omega"`
	Stable               bool     `json:"stable"`
	SampleSize           int64    `json:"sample_size"`
	Pairs                int64    `json:"pairs"`
	VerdictCount         int64    `json:"verdict_count"`
	FirstAttemptCount    int64    `json:"first_attempt_count"`
	FirstAttemptPassRate *float64 `json:"first_attempt_pass_rate"`
}

// ValidateRaw prevents a present but empty selector from widening a metrics read.
func (q *MetricsParams) ValidateRaw(params json.RawMessage) error {
	// Distinguish omitted selectors from explicitly empty or null ones.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(params, &fields); err != nil || fields == nil {
		return errors.New("expected metrics object")
	}
	for key, v := range map[string]string{"project_id": q.ProjectID, "engine": q.Engine, "model": q.Model, "gate_name": q.GateName} {
		if _, ok := fields[key]; ok && strings.TrimSpace(v) == "" {
			return errors.New("empty " + key)
		}
	}
	if (q.Model == "") != (q.GateName == "") || q.Model != "" && q.Engine == "" {
		return errors.New("model and gate_name require each other and engine")
	}
	return nil
}
