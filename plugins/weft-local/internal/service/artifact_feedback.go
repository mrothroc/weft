package service

import (
	"wefthq.dev/weft/core/executor"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

func artifactFindings(a *executor.ArtifactAck, findings []pluginreview.Finding) {
	a.Findings = make([]executor.ArtifactFinding, 0, len(findings))
	for _, f := range findings {
		a.Findings = append(a.Findings, executor.ArtifactFinding{Severity: f.Severity, Message: f.Message, Category: f.Category, Recommendation: f.RecommendationText(), RuleID: f.RuleID, TargetAnchor: f.TargetAnchor})
		a.Feedback = append(a.Feedback, f.Message)
	}
}
