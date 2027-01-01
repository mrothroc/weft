package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"wefthq.dev/weft/internal/daemon/daemonproto"
)

// EngineScorecardRow is one engine+model+effort+gate population read from the
// daemon metrics method. The engine comes from the map key returned by the
// provider because daemonproto.OmegaScore itself carries no engine field.
type EngineScorecardRow struct {
	Engine               string   `json:"engine"`
	Model                string   `json:"model"`
	Effort               string   `json:"effort"`
	Gate                 string   `json:"gate"`
	Evaluations          int64    `json:"evaluations"`
	FirstAttemptPassRate *float64 `json:"first_attempt_pass_rate"`
	Omega                float64  `json:"omega"`
	Stable               bool     `json:"stable"`
}

// ValidateScorecardSince checks the --since / since value shape accepted by
// the metrics method: RFC3339, a positive Go duration, or positive whole days.
func ValidateScorecardSince(value string) error {
	if value == "" {
		return nil
	}
	if _, err := time.Parse(time.RFC3339, value); err == nil {
		return nil
	}
	if days, ok := cutDaySuffix(value); ok {
		n, err := parsePositiveDays(days)
		if err != nil || n == 0 || n > uint64((1<<63-1)/(24*time.Hour)) {
			return fmt.Errorf("invalid since %q: use RFC3339, a positive duration like 24h, or whole days like 7d", value)
		}
		return nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		return fmt.Errorf("invalid since %q: use RFC3339, a positive duration like 24h, or whole days like 7d", value)
	}
	return nil
}

func cutDaySuffix(value string) (string, bool) {
	if len(value) < 2 || value[len(value)-1] != 'd' {
		return "", false
	}
	return value[:len(value)-1], true
}

func parsePositiveDays(value string) (uint64, error) {
	if value == "" {
		return 0, fmt.Errorf("empty days")
	}
	var n uint64
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not digits")
		}
		next := n*10 + uint64(r-'0')
		if next < n {
			return 0, fmt.Errorf("overflow")
		}
		n = next
	}
	return n, nil
}

// QueryEngineScorecard asks the active daemon provider for the broad omega
// metric and flattens the engine-keyed groups into deterministic scorecard rows.
// It performs no scoring of its own: all values come from the provider's
// EngineOmega computation.
func QueryEngineScorecard(ctx context.Context, invoke DaemonInvoke, projectID, since string) ([]EngineScorecardRow, error) {
	if invoke == nil {
		return nil, fmt.Errorf("engines scorecard unavailable: no daemon component configured")
	}
	if err := ValidateScorecardSince(since); err != nil {
		return nil, err
	}
	params, err := json.Marshal(daemonproto.MetricsParams{ProjectID: projectID, Since: since})
	if err != nil {
		return nil, fmt.Errorf("marshal daemon metrics request: %w", err)
	}
	raw, err := invoke(ctx, daemonproto.MethodMetrics, params)
	if err != nil {
		return nil, err
	}
	var metrics map[string]daemonproto.EngineMetrics
	if err := json.Unmarshal(raw, &metrics); err != nil {
		return nil, fmt.Errorf("decode daemon metrics: %w", err)
	}
	rows := make([]EngineScorecardRow, 0)
	for engine, entry := range metrics {
		groups := entry.Groups
		if len(groups) == 0 && (entry.VerdictCount > 0 || entry.SampleSize > 0 || entry.FirstAttemptCount > 0) {
			groups = []daemonproto.OmegaScore{entry.OmegaScore}
		}
		for _, group := range groups {
			rows = append(rows, EngineScorecardRow{
				Engine:               engine,
				Model:                group.Model,
				Effort:               group.Effort,
				Gate:                 group.GateName,
				Evaluations:          group.VerdictCount,
				FirstAttemptPassRate: group.FirstAttemptPassRate,
				Omega:                group.Omega,
				Stable:               group.Stable,
			})
		}
	}
	slices.SortFunc(rows, func(a, b EngineScorecardRow) int {
		return cmp.Or(
			cmp.Compare(a.Engine, b.Engine),
			cmp.Compare(a.Model, b.Model),
			cmp.Compare(a.Effort, b.Effort),
			cmp.Compare(a.Gate, b.Gate),
		)
	})
	return rows, nil
}
