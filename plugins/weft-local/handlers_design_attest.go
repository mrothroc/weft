package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"

	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

type attestDesignParams struct {
	Action             string          `json:"action"`
	TaskID             string          `json:"task_id"`
	StructuralReviewID string          `json:"structural_review_id"`
	ReviewerID         string          `json:"reviewer_id"`
	ReviewerKind       string          `json:"reviewer_kind"`
	Verdict            string          `json:"verdict"`
	Findings           json.RawMessage `json:"findings,omitempty"`
	FindingsFile       json.RawMessage `json:"findings_file,omitempty"`
}

func (p *Plugin) registerDesignAttestationHandler() {
	registerHandler(p, "designs", "attest", "design", func(ctx context.Context, req attestDesignParams) (HandlerResult, error) {
		findings, err := p.attestationFindings(req.Findings, req.FindingsFile)
		if err != nil {
			return HandlerResult{}, err
		}
		out, err := p.services.workflow.DesignAttestations.Attest(ctx, service.DesignAttestationCommand{
			TaskID: req.TaskID, StructuralReviewID: req.StructuralReviewID, ReviewerID: req.ReviewerID, ReviewerKind: req.ReviewerKind, Verdict: req.Verdict, Findings: findings,
		})
		if err != nil {
			return HandlerResult{}, designAttestationError(err)
		}
		return result(struct {
			*service.DesignAttestationResult
			DesignRevision   model.DesignRevision `json:"design_revision"`
			ApprovalRevision model.DesignRevision `json:"approval_revision"`
		}{
			DesignAttestationResult: out,
			DesignRevision:          designapproval.CurrentRevision(out.Design),
			ApprovalRevision:        out.Attestation.DesignRevision,
		}), nil
	})
}

func attestationInputError(rule, message string) error {
	return &ProtocolError{Code: "INVALID_PARAMS", Message: rule + ": " + message, Details: map[string]any{"rule": rule}}
}
func designAttestationError(err error) error {
	var refusal *designapproval.Refusal
	if errors.As(err, &refusal) {
		code := "INTERNAL"
		switch {
		case errors.Is(err, model.ErrForbidden):
			code = "FORBIDDEN"
		case errors.Is(err, model.ErrConflict):
			code = "CONFLICT"
		case errors.Is(err, model.ErrInvalid):
			code = "INVALID_PARAMS"
		case errors.Is(err, model.ErrNotFound):
			code = "NOT_FOUND"
		}
		return &ProtocolError{Code: code, Message: refusal.Error(), Details: map[string]any{"rule": refusal.Rule}}
	}
	return err
}

func (p *Plugin) attestationFindings(inline, file json.RawMessage) ([]pluginreview.Finding, error) {
	var findings []pluginreview.Finding
	// Null and empty arrays carry no inline findings, so a file may supply them.
	if strings.TrimSpace(string(inline)) == "null" {
		inline = nil
	} else if len(inline) > 0 {
		var err error
		findings, err = decodeAttestationFindings(inline)
		if err != nil {
			return nil, err
		}
		if len(findings) == 0 {
			inline = nil
		}
	}
	// A JSON null findings_file is absent, matching MCP clients that send null
	// for unset optional fields. A non-null non-string still fails below.
	if strings.TrimSpace(string(file)) == "null" {
		file = nil
	}
	if len(inline) > 0 && len(file) > 0 {
		return nil, attestationInputError("findings_mutually_exclusive", "supply findings or findings_file, never both")
	}
	if len(file) == 0 {
		return findings, nil
	}
	var name string
	if json.Unmarshal(file, &name) != nil || strings.TrimSpace(name) == "" {
		return nil, attestationInputError("findings_file_invalid", "findings_file must be a nonblank string")
	}
	if p.projectRootResolved == "" || p.projectRootResolveErr != nil {
		return nil, attestationInputError("findings_file_root_required", "configured project root required for findings_file")
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(p.projectRootResolved, name)
	}
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil {
		return nil, attestationInputError("findings_file_unreadable", "cannot resolve findings_file")
	}
	relative, err := filepath.Rel(p.projectRootResolved, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, attestationInputError("findings_file_outside_root", "findings_file must resolve inside the configured project root")
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return nil, attestationInputError("findings_file_regular_required", "findings_file must be a regular file")
	}
	root, err := os.OpenRoot(p.projectRootResolved)
	if err != nil {
		return nil, attestationInputError("findings_file_unreadable", "cannot open findings root")
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(relative)
	if err != nil {
		return nil, attestationInputError("findings_file_unreadable", "cannot read findings_file")
	}
	defer func() { _ = f.Close() }()
	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, attestationInputError("findings_file_regular_required", "findings_file must be a regular file")
	}
	const maximum = 256 * 1024
	if info.Size() > maximum {
		return nil, attestationInputError("findings_file_too_large", "findings_file exceeds 256 KiB")
	}
	inline, err = io.ReadAll(io.LimitReader(f, maximum+1))
	if err != nil {
		return nil, attestationInputError("findings_file_unreadable", "cannot read findings_file")
	}
	if len(inline) > maximum {
		return nil, attestationInputError("findings_file_too_large", "findings_file exceeds 256 KiB")
	}
	return decodeAttestationFindings(inline)
}

func decodeAttestationFindings(raw []byte) ([]pluginreview.Finding, error) {
	if err := jsonstrict.Validate(raw); err != nil {
		strict := err.(*jsonstrict.Error)
		return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error(), Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": strict.Rule}}
	}
	data := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(data, "[") {
		return nil, attestationInputError("findings_invalid", "findings must be a JSON array")
	}
	var elements []json.RawMessage
	if json.Unmarshal(raw, &elements) != nil {
		return nil, attestationInputError("findings_invalid", "findings must be one valid JSON array")
	}
	result := make([]pluginreview.Finding, 0, len(elements))
	for i, element := range elements {
		var fields map[string]json.RawMessage
		if json.Unmarshal(element, &fields) != nil || fields == nil {
			return nil, attestationInputError("findings_invalid", fmt.Sprintf("finding %d must be an object", i))
		}
		for name, value := range fields {
			switch name {
			case "severity", "category", "file", "message", "recommendation", "task_id", "source", "action_class":
				var str string
				if !strings.HasPrefix(strings.TrimSpace(string(value)), "\"") || json.Unmarshal(value, &str) != nil {
					return nil, attestationInputError("findings_invalid", fmt.Sprintf("finding %d string field is invalid", i))
				}
			case "line":
				var line int
				if strings.TrimSpace(string(value)) == "null" || json.Unmarshal(value, &line) != nil || line < 0 {
					return nil, attestationInputError("findings_invalid", fmt.Sprintf("finding %d line must be a nonnegative integer", i))
				}
			default:
				return nil, attestationInputError("findings_invalid", fmt.Sprintf("finding %d has an unknown field", i))
			}
		}
		var finding pluginreview.Finding
		if err := jsonstrict.Decode(element, &finding); err != nil {
			return nil, &ProtocolError{Code: "INVALID_PARAMS", Message: err.Error(), Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": err.(*jsonstrict.Error).Rule}}
		}
		result = append(result, finding)
	}
	return result, nil
}
