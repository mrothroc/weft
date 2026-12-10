package plugincheck

// Module-alignment reason codes.
//
// These are deliberately NOT part of internal/freshness. The freshness
// vocabulary describes the running binary (its build provenance and whether it
// is behind a source checkout); these codes describe how this plugin's declared
// module version relates to the host's. They are different bounded contexts that
// happen to share the shape "a short token explaining why an assessment is
// UNVERIFIABLE". Only ReasonDirtyBuild crosses between them, because it is the
// same proposition — the Go build reports a modified VCS tree — computed from
// the same vcs.modified build setting by both producers.
const (
	ReasonHostModuleMissing        = "host_module_missing"
	ReasonLocalReplacement         = "local_replacement"
	ReasonHostVersionUnavailable   = "host_version_unavailable"
	ReasonPluginVersionUnavailable = "plugin_version_unavailable"
	ReasonModuleVersionInvalid     = "module_version_invalid"

	// Assessment-level reasons (no per-module row exists to carry them).
	ReasonHostBuildInfoMissing   = "host_build_info_missing"
	ReasonPluginBuildInfoMissing = "plugin_build_info_missing"
	ReasonNoComparableModules    = "no_comparable_modules"
)
