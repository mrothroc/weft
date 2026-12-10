package weftlocal

import localmodel "wefthq.dev/weft/plugins/weft-local/internal/model"

const (
	EscalationStatusPending      = string(localmodel.EscalationStatusPending)
	EscalationStatusAcknowledged = string(localmodel.EscalationStatusAcknowledged)
	EscalationStatusResolved     = string(localmodel.EscalationStatusResolved)
	EscalationStatusDismissed    = string(localmodel.EscalationStatusDismissed)
)
