package pluginserver

import (
	"io/fs"

	"wefthq.dev/weft/plugins/weft-local/scriptrun"
)

// gateScriptRootEnv aliases the shared scriptrun root env var so pluginserver
// and its tests keep using the historical name.
const gateScriptRootEnv = scriptrun.RootEnv

// validateScriptPath confines a gate-script path through the shared scriptrun
// package.
func validateScriptPath(p string) (string, error) { return scriptrun.ValidatePath(p) }

// validateScriptPathAfterContainment is the shared scriptrun test seam.
func validateScriptPathAfterContainment(p string, f func()) (string, error) {
	return scriptrun.ValidatePathAfterContainment(p, f)
}

// resolveDir and scriptComponentTrust keep the historical unexported names so
// the pluginserver trust tests compile and run unchanged against the shared
// scriptrun implementation.
func resolveDir(p string) (string, error) { return scriptrun.ResolveDir(p) }

func scriptComponentTrust(info fs.FileInfo, rel string, isRoot, final bool) error {
	return scriptrun.ScriptComponentTrust(info, rel, isRoot, final)
}
