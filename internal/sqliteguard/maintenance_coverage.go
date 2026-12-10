package sqliteguard

import (
	"slices"
	"strings"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// CoverageDeclaration is compiled owner configuration, never a transport field
// or caller's ready bit. Required includes delegated and filesystem creators;
// Guarded lists only effects whose native boundaries have been proven. A partial
// declaration refuses the whole profile before any owner opens a writer.
type CoverageDeclaration struct {
	OwnerID, Revision string
	Required, Guarded []string
}

func (d CoverageDeclaration) Preflight(method string, p public.MaintenanceRequest) error {
	refuse := func(class string) error {
		err := public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, p.OperationID, p.Session.SessionID)
		if class != "" {
			err.Message += "; uncovered_effect_class=" + class
		}
		return err
	}
	if d.OwnerID != p.Session.Target.OwnerID || !public.ValidLifecycleID(d.Revision) || len(d.Required) == 0 {
		return refuse("")
	}
	required, guarded := slices.Clone(d.Required), slices.Clone(d.Guarded)
	slices.Sort(required)
	slices.Sort(guarded)
	for i, class := range required {
		if !public.ValidLifecycleID(class) || len(class) > 128 || strings.ContainsAny(class, "/\\") || i > 0 && class == required[i-1] {
			return refuse("")
		}
		if !slices.Contains(guarded, class) {
			return refuse(class)
		}
	}
	if !slices.Equal(required, guarded) {
		return refuse("")
	}
	return nil
}
