package model

const DesignApprovalOperatorOverride = "operator_override"

type DesignOperatorOverride struct {
	ID                     string         `json:"id"`
	TaskID                 string         `json:"task_id"`
	DesignID               string         `json:"design_id"`
	ApprovedBy             string         `json:"approved_by"`
	Reason                 string         `json:"reason"`
	OperatorPrincipal      string         `json:"operator_principal"`
	AuthorityRule          string         `json:"authority_rule"`
	DesignRevision         DesignRevision `json:"approval_revision"`
	AppliedDesignUpdatedAt string         `json:"applied_design_updated_at"`
	CreatedAt              string         `json:"created_at"`
}
