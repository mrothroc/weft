package executor

// CompletionPolicy describes the completion evidence selected by a placement.
type CompletionPolicy string

const (
	CompletionWorkspaceResult  CompletionPolicy = "workspace_result"
	CompletionProviderReported CompletionPolicy = "provider_reported"
)

// PlacementExecutionCapabilities is the negotiated configuration supplied by
// the trusted caller. All fields are values and are copied into the profile.
type PlacementExecutionCapabilities struct {
	Name                     string
	ExecutionSettingsVersion int
	RunStateVersion          int
	SessionAffinity          bool
	IndependentStageIdentity bool
	StageRange               bool
	ContextTransfer          bool
	CapacityFallback         bool
	ArtifactHooksVersion     int
	ManagedWorkspace         bool
	CompletionPolicy         CompletionPolicy

	// WorkerBindingVersion and DelegatedGatesVersion declare the named
	// provider's contract versions. Built-in profiles leave both unset.
	WorkerBindingVersion  int
	DelegatedGatesVersion int
}

// PlacementExecutionProfile is an immutable attachment used for admission
// and stage entry. The zero value supplies no placement authority.
type PlacementExecutionProfile struct {
	capabilities PlacementExecutionCapabilities
	policy       placementExecutionPolicy
}

type placementExecutionPolicy uint8

const (
	placementProfileMissing placementExecutionPolicy = iota
	placementProfileNamed
	placementProfilePool
	placementProfileAdhoc
	placementProfileUnattached
)

// NewPlacementExecutionProfile captures capabilities for a named provider.
// An empty or reserved built-in name yields an unattached profile.
func NewPlacementExecutionProfile(capabilities PlacementExecutionCapabilities) PlacementExecutionProfile {
	if capabilities.Name == "" {
		return PlacementExecutionProfile{}
	}
	if _, ok := BuiltinPlacementExecutionProfile(capabilities.Name); ok {
		return PlacementExecutionProfile{}
	}
	return PlacementExecutionProfile{capabilities: capabilities, policy: placementProfileNamed}
}

// Capabilities returns a copy of the profile's negotiated configuration.
func (p PlacementExecutionProfile) Capabilities() PlacementExecutionCapabilities {
	return p.capabilities
}

// IsNamed reports whether the trusted caller attached a named provider profile.
func (p PlacementExecutionProfile) IsNamed() bool {
	return p.policy == placementProfileNamed
}

// BuiltinPlacementExecutionProfile returns the compatibility profile for an
// existing in-tree placement.
func BuiltinPlacementExecutionProfile(name string) (PlacementExecutionProfile, bool) {
	capabilities := PlacementExecutionCapabilities{
		Name:                     name,
		ExecutionSettingsVersion: ExecutionSettingsVersion,
		RunStateVersion:          1,
		SessionAffinity:          true,
		IndependentStageIdentity: true,
		ArtifactHooksVersion:     1,
		ManagedWorkspace:         true,
		CompletionPolicy:         CompletionWorkspaceResult,
	}
	switch name {
	case "pool":
		return PlacementExecutionProfile{capabilities: capabilities, policy: placementProfilePool}, true
	case "adhoc":
		capabilities.StageRange = true
		return PlacementExecutionProfile{capabilities: capabilities, policy: placementProfileAdhoc}, true
	default:
		return PlacementExecutionProfile{}, false
	}
}

func compatibilityPlacementProfile(name string) PlacementExecutionProfile {
	if profile, ok := BuiltinPlacementExecutionProfile(name); ok {
		return profile
	}
	return PlacementExecutionProfile{
		capabilities: PlacementExecutionCapabilities{Name: name},
		policy:       placementProfileUnattached,
	}
}

func (p PlacementExecutionProfile) refusal(reason, capability, state, field string) *ExecutionPlacementError {
	return &ExecutionPlacementError{
		Reason: reason, Placement: p.capabilities.Name, Capability: capability, State: state, Field: field,
	}
}
