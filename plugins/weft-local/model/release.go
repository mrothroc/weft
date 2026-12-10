// Package model — release types (public proxy, see task.go).
//
// The Release alias was added so external test packages
// (e.g. internal/mcp_test) can construct plugin model.Release values for
// the plan gate's PlanInput.Release field without reaching into
// plugins/weft-local/internal/model (forbidden by Go's internal
// visibility rule).
//
// IsReleaseStatus + ReleaseProcessName were later added so the host alias
// bridge at internal/model/release.go can re-export the full release
// lifecycle surface. The proxy mirrors the 15-symbol bridge set so
// host-side consumers compile unchanged through the alias chain.

package model

import (
	internalmodel "wefthq.dev/weft/plugins/weft-local/internal/model"
)

// Release is the canonical plugin release entity. Identity matches the
// internal declaration so host and plugin code share one type.
type Release = internalmodel.Release

// CreateRelease holds the fields required to create a new release.
type CreateRelease = internalmodel.CreateRelease

// UpdateRelease holds the fields that may be modified on an existing
// release.
type UpdateRelease = internalmodel.UpdateRelease

// ReleaseStatus is the canonical release-lifecycle status type.
type ReleaseStatus = internalmodel.ReleaseStatus

// Release lifecycle status constants — sourced from the generated
// release lifecycle.
const (
	ReleaseStatusPlanned    = internalmodel.ReleaseStatusPlanned
	ReleaseStatusInProgress = internalmodel.ReleaseStatusInProgress
	ReleaseStatusDeployed   = internalmodel.ReleaseStatusDeployed
	ReleaseStatusCancelled  = internalmodel.ReleaseStatusCancelled
	ReleaseStatusArchived   = internalmodel.ReleaseStatusArchived
)

// ReleaseProcessName names the lifecycle process that drives Release
// transitions. Re-exported from the canonical plugin generator output.
const ReleaseProcessName = internalmodel.ReleaseProcessName

// ReleaseStatuses returns the canonical release-lifecycle statuses in
// deterministic order.
func ReleaseStatuses() []string { return internalmodel.ReleaseStatuses() }

// IsReleaseStatus reports whether value is a valid release lifecycle status.
func IsReleaseStatus(value string) bool {
	return internalmodel.IsReleaseStatus(value)
}
