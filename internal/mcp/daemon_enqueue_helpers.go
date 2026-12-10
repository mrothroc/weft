package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func (t *DaemonTool) listModelCatalog(ctx context.Context) ([]string, error) {
	if t.dispatch.modelLister != nil {
		models, err := t.dispatch.modelLister.ListModels(ctx)
		if err != nil {
			return nil, err
		}

		names := make([]string, 0, len(models))
		for _, model := range models {
			name := strings.TrimSpace(model.Name)
			if name != "" {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			return names, nil
		}
	}

	if t.dispatch.modelValidator == nil {
		return nil, nil
	}

	models, err := t.dispatch.modelValidator.ListAvailableModels(ctx)
	if err != nil {
		if errors.Is(err, ErrModelValidationUnavailable) {
			return nil, nil
		}
		return nil, err
	}
	return models, nil
}

// addEngineRecommendation enriches the enqueue result with an omega-based
// engine recommendation. If no executor was specified, picks the lowest-omega
// engine. If an executor was specified, includes a comparison note.
func (t *DaemonTool) addEngineRecommendation(ctx context.Context, result enqueueResult, specifiedEngine string) enqueueResult {
	since := time.Now().Add(-30 * 24 * time.Hour)
	raw, err := t.observe.metricsQuerier.GetOmegaMetrics(ctx, since)
	if err != nil {
		slog.Debug("omega metrics unavailable for recommendation", "error", err)
		return result
	}

	// Parse the omega result.
	var omegaData map[string]struct {
		Omega      float64 `json:"omega"`
		SampleSize int     `json:"sample_size"`
		Stable     bool    `json:"stable"`
	}
	if err := json.Unmarshal(raw, &omegaData); err != nil {
		slog.Debug("failed to parse omega metrics", "error", err)
		return result
	}

	if len(omegaData) == 0 {
		return result
	}

	// Build comparison map and find best engine.
	comparison := make(map[string]float64, len(omegaData))
	bestEngine := ""
	bestOmega := 2.0 // > max possible (1.0)
	hasStable := false

	for engine, data := range omegaData {
		comparison[engine] = data.Omega
		if data.Stable && data.Omega < bestOmega {
			bestEngine = engine
			bestOmega = data.Omega
			hasStable = true
		}
	}

	result.OmegaComparison = comparison

	if specifiedEngine == "" {
		// No executor specified — recommend one.
		if !hasStable {
			result.Reason = "insufficient data for recommendation (sample_size < 75 for all engines)"
		} else {
			result.RecommendedEngine = bestEngine
			result.Reason = fmt.Sprintf("lowest omega (%.3f) among engines with stable data", bestOmega)
		}
	} else {
		// Executor specified — include comparison if omega suggests a better option.
		if hasStable && bestEngine != specifiedEngine {
			specOmega, specExists := comparison[specifiedEngine]
			if specExists && bestOmega < specOmega {
				result.Reason = fmt.Sprintf("note: %s has lower omega (%.3f vs %.3f for %s)",
					bestEngine, bestOmega, specOmega, specifiedEngine)
			}
		}
	}

	return result
}

func (t *DaemonTool) resolveWorkflowSpec(name string) (*WorkflowEnqueueSpec, string, error) {
	return t.dispatchService().ResolveWorkflowSpec(name)
}
func jitterDuration(base time.Duration) time.Duration { return dispatch.JitterDuration(base) }
