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
	"wefthq.dev/weft/internal/pathutil"
	"wefthq.dev/weft/internal/provenance"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	"wefthq.dev/weft/plugins/weft-local/internal/codefiles"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/releasecode"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewbudget"
	"wefthq.dev/weft/plugins/weft-local/internal/reviewchain"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	codereviewwire "wefthq.dev/weft/plugins/weft-local/reviewadapter/codereviewwire"
	"wefthq.dev/weft/plugins/weft-local/reviewer"
)

func (p *Plugin) reviewReleaseCode(ctx context.Context, req codeReviewParams) (HandlerResult, error) {
	fail := func(err error) (HandlerResult, error) {
		return HandlerResult{}, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
	}
	if req.ProjectID == "" || req.ReleaseID == "" {
		return fail(fmt.Errorf("project_id and release_id must be supplied together"))
	}
	if _, err := releasecode.ReviewRecipient(ctx); err != nil {
		return fail(err)
	}
	if !filepath.IsAbs(req.Root) {
		return fail(fmt.Errorf("release review root must be an absolute deploy checkout"))
	}
	root, ok := p.reviewRootResolvedIfAllowed(req.Root)
	if !ok {
		return fail(fmt.Errorf("release review root is not allowed"))
	}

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
	head, err := releasecode.Head(ctx, root)
	if err != nil {
		return fail(err)
	}
	policy, err := reviewchain.LoadPolicy(ctx, root, head)
	if err != nil {
		return fail(err)
	}
	scope := reviewchain.ReleaseScope{ProjectID: req.ProjectID, ReleaseID: req.ReleaseID, HeadCommit: head, Root: root, Guidance: req.Guidance, Focus: req.Focus}
	chain, unlock, err := service.NewReleaseCodeReviewService(p.store).BeginChain(ctx, scope, policy)
	if err != nil {
		return fail(err)
	}
	defer unlock()
	rawFiles := coalesceID(req.CodeFiles, req.Files)
	declared := codefiles.Parse(rawFiles)
	if err := strictDeclaredRoster(rawFiles, declared); err != nil {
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
	var rawBase []byte
	if ref := strings.TrimSpace(req.BaseRef); ref != "" {
		rawBase, err = releasecode.Git(ctx, root, 256, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
		if err != nil {
			return fail(err)
		}
	} else {
		targetRef := "@{upstream}"
		if _, err := reviewUpstream(ctx, root); err != nil {
			targetRef = "refs/remotes/origin/HEAD"
		}
		rawBase, err = releasecode.Git(ctx, root, 256, "merge-base", head, targetRef)
		if err != nil {
			return fail(errors.New("release review: no base could be derived; pass --base-ref"))
		}
	}
	base := strings.TrimSpace(string(rawBase))
	if _, err := releasecode.Git(ctx, root, 256, "merge-base", "--is-ancestor", base, head); err != nil {
		return fail(errors.New("release review base must be an ancestor of HEAD"))
	}
	changed, err := releasecode.ResultRoster(ctx, root, base, head)
	if err != nil {
		return fail(err)
	}
	if len(changed) == 0 {
		return fail(errors.New("release review requires a nonempty commit interval"))
	}
	status := map[string]string{}
	for _, f := range changed {
		status[f.Path] = f.Status
	}
	var roster []reviewer.File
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
		lexical, err := filepath.Rel(root, filepath.Clean(path))
		if err != nil {
			return fail(err)
		}
		name := filepath.ToSlash(lexical)
		if status[name] == "D" {
			if seen[name] {
				return fail(errors.New("duplicate review path"))
			}
			blob, err := releasecode.Blob(ctx, root, base, name)
			if err != nil {
				return fail(err)
			}
			if err := budget.Add(name, len(blob)); err != nil {
				return fail(err)
			}
			if !utf8.Valid(blob) || bytes.IndexByte(blob, 0) >= 0 {
				return fail(errors.New("binary or unsupported text review input"))
			}
			seen[name] = true
			roster = append(roster, reviewer.File{Path: name, Status: "D", Bytes: int64(len(blob)), SHA256: releasecode.Hash(blob)})
			files = append(files, codegate.CodeFile{Path: name, Content: string(blob)})
			continue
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
		blob, err := releasecode.Blob(ctx, root, head, rel)
		if err != nil {
			return fail(err)
		}
		if releasecode.Hash(blob) != releasecode.Hash(b) {
			return fail(fmt.Errorf("loaded review bytes do not match committed file"))
		}
		kind := status[rel]
		if kind == "" {
			kind = "C"
		}
		roster = append(roster, reviewer.File{Path: rel, Status: kind, Bytes: int64(len(blob)), SHA256: releasecode.Hash(blob)})
		files = append(files, codegate.CodeFile{Path: rel, Content: string(blob)})
	}
	for _, f := range changed {
		if !seen[f.Path] {
			return fail(fmt.Errorf("missing changed review path %q", f.Path))
		}
	}
	sourceSHA, err := codereviewwire.ExpectedSHA(files, root, req.Guidance, req.ProjectID, req.ReleaseID)
	if err != nil {
		return fail(err)
	}
	run, err := chain.Run(ctx, base, roster, files, sourceSHA)
	if err != nil {
		return fail(err)
	}
	last := run.Steps[len(run.Steps)-1]
	if run.Stop == reviewchain.StopInability {
		return fail(errors.New(last.Outcome.Reason))
	}
	row := chain.Result
	if row == nil {
		return fail(errors.New("missing review result"))
	}
	evidence, err := releasecode.DecodeReviewEvidence(row.EvidenceJSON)
	if err != nil {
		return fail(err)
	}
	verdict := row.Verdict
	if verdict == releasecode.DispositionStructural {
		verdict = "approved"
	}
	if run.Stop == reviewchain.StopPendingAttestation {
		verdict = string(run.Stop)
	}
	if run.Stop == reviewchain.StopVeto && verdict == "approved" {
		verdict = "needs_revision"
	}
	disposition := strings.ToUpper(verdict)
	sourceInfo := provenance.NormalizeSource("local", "")
	response := map[string]any{
		"status": verdict, "disposition": disposition, "findings": evidence.Findings,
		"review_id": row.ID, "evidence": struct {
			releasecode.EvidenceV2
			Commit string `json:"reviewed_commit_sha"`
		}{evidence, head}, "source_sha": row.SourceSHA,
		"review_source": sourceInfo, "source": sourceInfo.Source, "provider": sourceInfo.Provider,
		"mode": sourceInfo.Mode, "trust": sourceInfo.Trust, "review_kind": last.Kind, "plugin_source": "weft-local",
	}
	if chain.Pending != nil {
		response["pending_slot"] = chain.Pending.Reviewer.ID
		response["input_id"] = chain.Pending.InputID
	}
	summary := structuralPolicySummary("The declared files at the recorded commit", disposition)
	newStructuralReviewReport(chain.Static.Checks, codeReviewLimitation, summary).addTo(response)
	if freshnessWarning != "" {
		response[reviewRootWarningKey] = map[string]any{"status": "warning", "message": freshnessWarning}
	}
	if req.Async {
		return result(wrapAsyncReview("code_review", response)), nil
	}
	return result(response), nil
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
