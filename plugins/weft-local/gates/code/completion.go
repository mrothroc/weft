package code

import (
	"context"
	"fmt"
	"go/ast"
	"go/token"
	"strings"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

type Evaluation struct {
	Findings     []gate.Finding
	Applicable   []int
	Completed    []int
	Complete     bool
	CheckResults []gate.StructuralCheck
}

// EvaluateComplete distinguishes zero findings from a partial or failed evaluation.
func (g *StaticGate) EvaluateComplete(ctx context.Context, input CodeInput) (*Evaluation, error) {
	result := &Evaluation{Findings: []gate.Finding{}}
	if len(input.Files) == 0 {
		return result, fmt.Errorf("empty review evaluation")
	}
	roster := make(map[string]struct{})
	var report staticCheckReport
	for _, f := range input.Files {
		roster[f.Path] = struct{}{}
	}
	for _, f := range input.Files {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if strings.TrimSpace(f.Path) == "" {
			return result, fmt.Errorf("missing reviewed file path")
		}
		checks := lineChecksForFile(f)
		applicable := 1 + len(checks)
		var fset *token.FileSet
		var parsed *ast.File
		if isGoFile(f) {
			applicable++
			var err error
			fset, parsed, err = parseGoFile(f)
			if err != nil {
				return result, fmt.Errorf("incomplete Go parse: %w", err)
			}
		}
		companionCheck := hasCompanionTestCheck(f)
		if companionCheck {
			applicable++
		}
		result.Applicable = append(result.Applicable, applicable)
		findings, err := checkLineFindingsComplete(ctx, f, checks...)
		if err != nil {
			return result, fmt.Errorf("incomplete static scan: %w", err)
		}
		result.Findings = append(result.Findings, withFile(checkFileIntegrity(f), f.Path)...)
		report.record(fileIntegrity, "")
		result.Findings = append(result.Findings, withFile(findings, f.Path)...)
		for _, check := range checks {
			report.record(check.id, "")
		}
		if companionCheck {
			result.Findings = append(result.Findings, withFile(checkTesting(f, roster), f.Path)...)
			report.record(companionTestPresence, "")
		}
		if parsed != nil {
			result.Findings = append(result.Findings, withFile(checkBestPractices(f, fset, parsed), f.Path)...)
			report.record(goSyntaxAndLength, "")
		}
		result.Completed = append(result.Completed, applicable)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.Complete = true
	result.CheckResults = report.results()
	return result, nil
}

// withFile gives every finding produced for one file the file's roster path
// where the check did not already set one. It only touches File: messages,
// severities, recommendations and the per-file check accounting are unchanged.
// EvaluateComplete owns scoped attribution; Check (the unscoped diagnostic
// path) is deliberately untouched.
func withFile(findings []gate.Finding, path string) []gate.Finding {
	for i := range findings {
		if findings[i].File == "" {
			findings[i].File = path
		}
	}
	return findings
}

// WouldVetoScoped reports whether any finding carries a severity that would
// veto a release-scoped approval (HIGH or CRITICAL). It is the single severity
// rule behind both ScopedDisposition and the unscoped review envelope's
// scoped_would_veto field, so the two surfaces cannot drift: an unscoped review
// that would fail the deploy gate must say so even when the weighted score
// alone would pass.
func WouldVetoScoped(findings []gate.Finding) bool {
	for _, f := range findings {
		if gate.IsScopedBlockingSeverity(f.Severity) {
			return true
		}
	}
	return false
}

func ScopedDisposition(findings []gate.Finding, score float64) string {
	if WouldVetoScoped(findings) {
		return gate.DispositionNeedsRevision
	}
	return gate.DeriveDispositionWithPolicy(score, gate.ScoringPolicyFromThreshold(DefaultThreshold))
}

func (e *Evaluation) Validate(fileCount int) error {
	if e == nil || !e.Complete || fileCount <= 0 || e.Findings == nil || len(e.Applicable) != fileCount || len(e.Completed) != fileCount {
		return fmt.Errorf("incomplete static review result")
	}
	for i := range e.Applicable {
		if e.Applicable[i] <= 0 || e.Completed[i] != e.Applicable[i] {
			return fmt.Errorf("incomplete static check accounting")
		}
	}
	return nil
}
