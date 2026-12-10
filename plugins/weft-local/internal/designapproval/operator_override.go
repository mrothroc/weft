package designapproval

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/operator"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
)

const HistoricalApprover = "system:mcp-update"

func Guidance(taskID, designID string) string {
	return fmt.Sprintf("Run weft designs review --task-id %s, then have an independent reviewer run weft designs attest. If review is unavailable, the audited operator override approval is recorded separately from a review. Run weft designs update %s --status approved --approver <name> --override-reason <reason>.", taskID, designID)
}

func CurrentRevision(design *model.Design) model.DesignRevision {
	return model.DesignRevision{
		ContentSHA:      pluginreview.DesignContentSHA(design.Content),
		DesignUpdatedAt: timefmt.Format(design.UpdatedAt),
	}
}

func NamedApprover(name string) bool {
	return name != "" && strings.TrimSpace(name) == name && name != HistoricalApprover && name != model.SystemAgentID
}

func ValidOverride(design *model.Design, record *model.DesignOperatorOverride) bool {
	if record == nil || strings.TrimSpace(record.ID) == "" || record.DesignID != design.ID || record.TaskID != design.TaskID ||
		!NamedApprover(record.ApprovedBy) || strings.TrimSpace(record.Reason) == "" ||
		!operator.ValidPrincipal(record.OperatorPrincipal) || record.AuthorityRule != operator.LocalUIDRule ||
		design.Status != string(model.DesignStatusApproved) || strings.TrimSpace(design.Content) == "" {
		return false
	}
	current := CurrentRevision(design)
	if record.DesignRevision.ContentSHA != current.ContentSHA || record.AppliedDesignUpdatedAt != current.DesignUpdatedAt {
		return false
	}
	source, sourceErr := timefmt.Parse(record.DesignRevision.DesignUpdatedAt)
	created, createdErr := timefmt.Parse(record.CreatedAt)
	return sourceErr == nil && createdErr == nil && timefmt.Format(source) == record.DesignRevision.DesignUpdatedAt &&
		timefmt.Format(created) == record.CreatedAt && source.Before(design.UpdatedAt) && !created.Before(design.UpdatedAt)
}

func (r Resolution) SatisfiesReview() bool {
	return r.ApprovalValid && (r.ApprovalSource == model.DesignApprovalAttestation || r.ApprovalSource == model.DesignApprovalGrandfathered)
}
