package adhoclease

import (
	"slices"
	"strings"
)

// releasedGrantStates is the shared classification for Go and SQL consumers.
var releasedGrantStates = [...]string{"terminal", "revoked", "declined"}

// GrantReleased reports whether a persisted grant has retired its authority.
// Release alone proves neither successful delivery nor process or binding drain.
// Unknown states fail closed, as do acquiring, active, settling and revoking.
func GrantReleased(state string) bool {
	return slices.Contains(releasedGrantStates[:], state)
}

// GrantReleasedStatesSQL returns the parenthesized SQL IN-list corresponding to
// GrantReleased. Its values are package-owned persisted states, never caller input.
func GrantReleasedStatesSQL() string {
	return "('" + strings.Join(releasedGrantStates[:], "','") + "')"
}
