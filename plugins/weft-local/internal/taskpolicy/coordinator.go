package taskpolicy

// CoordinatorAgentID is the reserved agent sentinel that grants
// owner-override and admin-recovery privileges over task claims. An actor
// presenting this ID may complete or release a task claimed by any owner,
// and repair/audit subsystems attribute automatic lifecycle fixups to it.
//
// This is the single source of truth for the sentinel value. Every site that
// previously hardcoded the literal (task service, sharedtasks authorizer,
// shared begin-work handler, the daemon-lock zombie repair, and the
// pre-migration repair SQL) references this constant so the privileged value
// cannot drift across the plugin.
const CoordinatorAgentID = "*coordinator*"

// IsCoordinatorOverride reports whether agentID is the coordinator sentinel
// that grants owner-override + admin-recovery privileges.
func IsCoordinatorOverride(agentID string) bool {
	return agentID == CoordinatorAgentID
}

// CanOverrideClaimOwner reports whether agentID is permitted to override
// claim ownership: either it matches the current claim owner, or it is the
// coordinator sentinel.
func CanOverrideClaimOwner(claimedBy, agentID string) bool {
	return claimedBy == agentID || IsCoordinatorOverride(agentID)
}
