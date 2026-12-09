package weftlocal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/pathutil"
	"wefthq.dev/weft/internal/provenance"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/internal/codefiles"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	review "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewbudget"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	codereviewwire "wefthq.dev/weft/plugins/weft-local/reviewadapter/codereviewwire"
)

func (p *Plugin) reviewReleaseCode(ctx context.Context, req codeReviewParams) (HandlerResult, error) {
	fail := func(err error) (HandlerResult, error) {
		return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
	}
	if req.ProjectID == "" || req.ReleaseID == "" {
		return fail(fmt.Errorf("project_id and release_id must be supplied together"))
	}
	active, err := releasecode.ActiveProvider(ctx)
	if err != nil {
		return fail(err)
	}
	snapshot, err := transport.RuntimeContextFromContext(ctx)
	if err != nil {
		return fail(err)
	}
	if snapshot.Recipient != active {
		return fail(fmt.Errorf("run the release-scoped review with the active review:code provider %q (%s)", active.PluginID, active.DiscoverySource))
	}
	rawFiles := coalesceID(req.CodeFiles, req.Files)
	declared := codefiles.Parse(rawFiles)
	svc := service.NewReleaseCodeReviewService(p.store)
	marker, err := svc.BeginReleaseCodeReview(ctx, releasecode.Evidence{Version: releasecode.Version, Provider: releasecode.Provider{ID: active.PluginID, Source: active.DiscoverySource, Evaluator: "static", EvaluatorVersion: "1", PolicyVersion: "2"}, ProjectID: req.ProjectID, ReleaseID: req.ReleaseID, Declared: declared, Guidance: req.Guidance, Focus: req.Focus, Actor: "evaluator/system"})
	if err != nil {
		return fail(err)
	}
	e, err := releasecode.Decode(marker.EvidenceJSON)
	if err != nil {
		return fail(err)
	}
	if err := strictDeclaredRoster(rawFiles, declared); err != nil {
		return fail(err)
	}
	if !filepath.IsAbs(req.Root) {
		return fail(fmt.Errorf("release review root must be an absolute deploy checkout"))
	}
	root, ok := p.reviewRootResolvedIfAllowed(req.Root)
	if !ok {
		return fail(fmt.Errorf("release review root is not allowed"))
	}
	e.Root = root
	release, err := p.store.GetRelease(ctx, req.ReleaseID)
	if err != nil {
		return fail(err)
	}
	target, err := gates.ResolveTargetRepo(release.Labels, root)
	if err != nil {
		return fail(err)
	}
	if target.Status != gates.ResolutionResolved {
		return fail(errors.New(gates.ReleaseCodeReviewTargetRefusal(req.ReleaseID, target)))
	}
	if len(target.Roots) != 1 || target.Roots[0] != root {
		return fail(fmt.Errorf("release review root must match the release target repository root"))
	}
	e.Commit, err = releasecode.Head(ctx, root)
	if err != nil {
		return fail(err)
	}
	if err := releasecode.Clean(ctx, root); err != nil {
		return fail(err)
	}
	// Refuse to certify a tree that does not contain the change: a stale root
	// grades the wrong bytes and can return a clean scoped verdict, so the
	// check runs beside the HEAD and cleanliness gates. A warning means
	// freshness could not be established and is recorded on the result.
	freshnessWarning, freshnessErr := reviewRootFreshness(ctx, root, req.BaseRef)
	if freshnessErr != nil {
		return HandlerResult{}, freshnessErr
	}
	budget := reviewbudget.New()
	var files []codegate.CodeFile
	seen := map[string]bool{}
	for _, path := range declared {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fail(err)
		}
		if !pathutil.Within(root, resolved) {
			return fail(fmt.Errorf("review path escapes allowed root"))
		}
		rel, err := filepath.Rel(root, resolved)
		if err != nil {
			return fail(err)
		}
		rel = filepath.ToSlash(rel)
		// Aliases and symlink substitutions cannot silently replace the declared roster.
		lexical, err := filepath.Rel(root, filepath.Clean(path))
		if err != nil {
			return fail(err)
		}
		if filepath.ToSlash(lexical) != rel || seen[rel] {
			return fail(fmt.Errorf("duplicate or substituted review path"))
		}
		seen[rel] = true
		info, err := os.Stat(resolved)
		if err != nil {
			return fail(err)
		}
		if !info.Mode().IsRegular() {
			return fail(fmt.Errorf("review input must be a regular file"))
		}
		if err := budget.PreCheck(rel, info.Size()); err != nil {
			return fail(err)
		}
		f, err := os.Open(resolved)
		if err != nil {
			return fail(err)
		}
		b, readErr := io.ReadAll(io.LimitReader(f, releasecode.MaxBytes()+1))
		closeErr := f.Close()
		if readErr != nil {
			return fail(readErr)
		}
		if closeErr != nil {
			return fail(closeErr)
		}
		if err := budget.Add(rel, len(b)); err != nil {
			return fail(err)
		}
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			return fail(fmt.Errorf("binary or unsupported text review input"))
		}
		blob, err := releasecode.Blob(ctx, root, e.Commit, rel)
		if err != nil {
			return fail(err)
		}
		if releasecode.Hash(blob) != releasecode.Hash(b) {
			return fail(fmt.Errorf("loaded review bytes do not match committed file"))
		}
		e.Files = append(e.Files, releasecode.File{Path: rel, Bytes: int64(len(b)), SHA256: releasecode.Hash(b)})
		files = append(files, codegate.CodeFile{Path: rel, Content: string(b)})
	}
	evaluation, err := codegate.NewStaticGate().EvaluateComplete(ctx, codegate.CodeInput{Files: files, Focus: req.Focus, Guidance: req.Guidance})
	if err != nil {
		return fail(err)
	}
	if err := evaluation.Validate(len(files)); err != nil {
		return fail(err)
	}
	for i := range e.Files {
		e.Files[i].ApplicableChecks = evaluation.Applicable[i]
		e.Files[i].CompletedChecks = evaluation.Completed[i]
	}
	e.Complete = true
	e.Reason = "complete static checks of declared files"
	e.Score = review.Score(evaluation.Findings, codegate.CodeDimensions)
	disposition := codegate.ScopedDisposition(evaluation.Findings, e.Score)
	verdict := strings.ToLower(disposition)
	findings, err := json.Marshal(evaluation.Findings)
	if err != nil {
		return fail(err)
	}
	sourceSHA, err := codereviewwire.ExpectedSHA(files, root, req.Guidance, req.ProjectID, req.ReleaseID)
	if err != nil {
		return fail(err)
	}
	row, err := svc.CompleteReleaseCodeReview(ctx, e, verdict, string(findings), sourceSHA)
	if err != nil {
		return fail(err)
	}
	sourceInfo := provenance.NormalizeSource("local", "")
	response := map[string]any{
		"status": verdict, "disposition": disposition, "findings": evaluation.Findings,
		"review_id": row.ID, "evidence": publicCodeReviewEvidence{Evidence: e}, "source_sha": row.SourceSHA,
		"review_source": sourceInfo, "source": sourceInfo.Source, "provider": sourceInfo.Provider,
		"mode": sourceInfo.Mode, "trust": sourceInfo.Trust, "review_kind": "static", "plugin_source": "weft-local",
	}
	summary := structuralPolicySummary("The declared files at the recorded commit", disposition)
	newStructuralReviewReport(evaluation.CheckResults, codeReviewLimitation, summary).addTo(response)
	if freshnessWarning != "" {
		response[reviewRootWarningKey] = map[string]any{"status": "warning", "message": freshnessWarning}
	}
	if req.Async {
		return result(wrapAsyncReview("code_review", response)), nil
	}
	return result(response), nil
}

// The outer field shadows the persisted policy score in the public JSON
// projection. Deploy reads the full evidence directly from its storage row.
type publicCodeReviewEvidence struct {
	releasecode.Evidence
	Score *float64 `json:"score,omitempty"`
}

func strictDeclaredRoster(raw string, parsed []string) error {
	var declared []string
	if strings.HasPrefix(strings.TrimSpace(raw), "[") {
		if err := json.Unmarshal([]byte(raw), &declared); err != nil {
			return fmt.Errorf("invalid code_files JSON: %w", err)
		}
	} else {
		declared = strings.Split(raw, ",")
	}
	if len(declared) == 0 || len(parsed) == 0 || len(declared) != len(parsed) {
		return fmt.Errorf("blank or excluded review paths")
	}
	for _, s := range declared {
		if strings.TrimSpace(s) == "" {
			return fmt.Errorf("blank review path")
		}
		if strings.TrimSpace(s) != s {
			return fmt.Errorf("untrimmed review path: %q", s)
		}
	}
	return nil
}
