// Package model — design types (public proxy, see task.go).

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

type Design = internalmodel.Design
type CreateDesign = internalmodel.CreateDesign
type UpdateDesign = internalmodel.UpdateDesign
type DesignStatus = internalmodel.DesignStatus

const (
	DesignStatusDraft    = internalmodel.DesignStatusDraft
	DesignStatusApproved = internalmodel.DesignStatusApproved
	DesignStatusRejected = internalmodel.DesignStatusRejected
	DesignProcessName    = internalmodel.DesignProcessName
)

func DesignStatuses() []string { return internalmodel.DesignStatuses() }
func IsDesignStatus(value string) bool {
	return internalmodel.IsDesignStatus(value)
}
