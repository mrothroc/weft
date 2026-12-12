package cli

import "runtime/debug"

// Version is set at build time via ldflags (e.g. -ldflags "-X ...cli.Version=1.0.0").
// When a build does not set it (a plain `go install`), effectiveVersion falls
// back to the main module version embedded in the binary.
var Version = "dev"

// readBuildInfo is the build-info source behind effectiveVersion. It is a
// variable so a test can inject a build result without a real go-install
// binary.
var readBuildInfo = debug.ReadBuildInfo

// effectiveVersion returns the one version weft reports everywhere: the -X
// linker version when a build set it, otherwise the main module version from
// debug.ReadBuildInfo. "(devel)" and an empty main version are not real
// versions, so those fall back to the linker value (normally "dev").
func effectiveVersion() string {
	if Version != "" && Version != "dev" {
		return Version
	}
	if info, ok := readBuildInfo(); ok && info != nil {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	if Version != "" {
		return Version
	}
	return "dev"
}
