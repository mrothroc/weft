package weftlocal

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (p *Plugin) addDesignApprovalReadback(ctx context.Context, resp map[string]any, design *model.Design) error {
	resolved, err := designapproval.ResolveDesign(ctx, designapproval.PortsFromStore(p.store), design)
	if err != nil {
		return err
	}
	writeApprovalFields(resp, resolved)
	resp["structural_review"] = nil
	revision := resolved.DesignRevision
	if resolved.ApprovalValid && resolved.Attestation != nil {
		revision = resolved.Attestation.DesignRevision
	}
	reader, ok := p.store.(storage.DesignAttestationContextReader)
	if !ok {
		return fmt.Errorf("structural receipt reader unavailable: %w", model.ErrServiceUnavailable)
	}
	row, err := reader.GetLatestStructuralDesignReview(ctx, design.ID, revision)
	if errors.Is(err, model.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if row == nil {
		return fmt.Errorf("structural receipt reader returned no evidence")
	}
	receipt, err := pluginreview.DecodeStructuralDesignReceipt(row.EvidenceJSON)
	if err != nil {
		return err
	}
	resp["structural_review"] = map[string]any{"structural_review_id": row.ID, "reviewed_revision": model.DesignRevision{ContentSHA: receipt.ContentSHA, DesignUpdatedAt: receipt.DesignUpdatedAt}, "receipt": receipt}
	return nil
}

func (p *Plugin) designApprovalView(ctx context.Context, design *model.Design) (map[string]any, error) {
	view := designResultMap(design)
	resolved, err := designapproval.ResolveDesign(ctx, designapproval.PortsFromStore(p.store), design)
	if err != nil {
		return nil, err
	}
	writeApprovalFields(view, resolved)
	return view, nil
}

func writeApprovalFields(resp map[string]any, resolved designapproval.Resolution) {
	resp["approval_source"] = resolved.ApprovalSource
	resp["approval_valid"] = resolved.ApprovalValid
	resp["approval_rule"] = resolved.Rule
	resp["attestation"] = resolved.Attestation
	resp["legacy_grandfather"] = resolved.LegacyGrandfather
	resp["operator_override"] = resolved.OperatorOverride
	resp["design_revision"] = resolved.DesignRevision
	resp["approval_revision"] = resolved.ApprovalRevision()
	if override := resolved.OperatorOverride; override != nil {
		resp["approved_by"] = override.ApprovedBy
		resp["approved_at"] = override.CreatedAt
	}
}
