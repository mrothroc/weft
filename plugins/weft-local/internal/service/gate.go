package service

import (
	"context"
	"fmt"
	"log/slog"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

// GateRunner abstracts gate evaluation for testability.
// The Orchestrator satisfies this interface via its RunGate method.
//
// The runner returns the canonical SDLC plugin DTO
// (pluginreview.ReviewResult) directly. This package's GateService is a
// per-plugin shim retained for legacy plugin-internal call sites; the
// shared core implementation in internal/service.GateService is what
// production wiring uses.
type GateRunner interface {
	RunGate(ctx context.Context, gateName string, artifact any) (*pluginreview.ReviewResult, error)
}

// GateService provides a generic gate evaluation + result caching layer.
// MCP tools call this instead of holding the Orchestrator and
// ReviewResultService directly, removing duplicated caching logic.
//
// Domain-specific concerns (design section parsing, plan input building)
// remain in the calling MCP tools. GateService is purely a gate runner
// that caches the outcome.
type GateService struct {
	orchestrator GateRunner
	resultSvc    *ReviewResultService
}

// NewGateService creates a GateService.
// runner must not be nil. resultSvc may be nil, in which case caching is skipped.
func NewGateService(runner GateRunner, resultSvc *ReviewResultService) (*GateService, error) {
	if runner == nil {
		return nil, fmt.Errorf("gate: runner must not be nil")
	}
	return &GateService{
		orchestrator: runner,
		resultSvc:    resultSvc,
	}, nil
}

// RunGate evaluates a named gate and caches the result.
//
// entityID and reviewType are used only for result caching; they identify
// the reviewed entity (task ID for design reviews, release ID for plan
// reviews) and the review kind (model.ReviewType* constants).
func (s *GateService) RunGate(ctx context.Context, gateName string, entityID string, reviewType string, artifact any) (*pluginreview.ReviewResult, error) {
	result, err := s.orchestrator.RunGate(ctx, gateName, artifact)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, nil
	}

	// Cache the result. This is fail-safe: cache errors must never mask a
	// successful gate evaluation.
	//
	// CacheResult accepts agentName + variadic ReviewResultCacheOption. This call
	// site does not have a release_id or source_sha in hand, so we pass
	// model.SystemAgentID and no options.
	if s.resultSvc != nil {
		env := gateResultToReviewCacheEnvelope(ctx, result)
		if _, cacheErr := s.resultSvc.CacheResult(ctx, entityID, reviewType, model.SystemAgentID, env); cacheErr != nil {
			slog.WarnContext(ctx, "failed to cache gate result",
				"gate", gateName,
				"entity_id", entityID,
				"review_type", reviewType,
				"error", cacheErr,
			)
		}
	}

	return result, nil
}

func gateResultToReviewCacheEnvelope(ctx context.Context, result *pluginreview.ReviewResult) *ReviewCacheEnvelope {
	if result == nil {
		return nil
	}
	findings := make([]pluginreview.Finding, len(result.Findings))
	for i, f := range result.Findings {
		findings[i] = pluginreview.Finding{
			Severity:       f.Severity,
			Category:       f.Category,
			Message:        f.Message,
			Recommendation: f.Recommendation,
			ActionClass:    f.ActionClass,
		}
	}

	var status string
	switch result.Disposition {
	case pluginreview.DispositionApproved:
		status = model.ReviewVerdictApproved
	case pluginreview.DispositionNeedsRevision:
		status = model.ReviewVerdictNeedsRevision
	default:
		slog.WarnContext(ctx, "unknown gate disposition, passing through",
			"disposition", result.Disposition)
		status = result.Disposition
	}

	return &ReviewCacheEnvelope{
		Status:   status,
		Findings: findings,
	}
}
