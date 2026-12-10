package config

import (
	"log/slog"
	"sync"
)

// deprecatedModeKey is the retired deployment-mode config key. The
// basic/local/cloud deployment-mode concept was removed: component ownership
// is now resolved purely by source precedence (project > user > installed >
// embedded > bundled). A "mode" key in a config.json is no longer honored — it
// is ignored, and the operator is warned once per process so they can delete
// the dead key.
const deprecatedModeKey = "mode"

// modeDeprecationWarned ensures the deprecation notice is emitted at most once
// per process regardless of how many tiers or Resolve calls observe the stale
// key. Resetting it is only needed in tests (resetModeDeprecationWarning).
var modeDeprecationWarned sync.Once

// warnDeprecatedModeKey emits a one-time WARN telling the operator that the
// "mode" key in their config is deprecated and ignored. It is safe to call
// from any tier of Resolve; the underlying sync.Once collapses repeated calls
// into a single log line. configPath is included so the operator knows which
// file to edit.
func warnDeprecatedModeKey(configPath string) {
	modeDeprecationWarned.Do(func() {
		slog.Warn(
			"the \"mode\" config key is deprecated and ignored; plugin source precedence determines capability ownership. Remove the key from your config.",
			"key", deprecatedModeKey,
			"config_path", configPath,
		)
	})
}

// rawHasModeKey reports whether a parsed config map declares the retired
// "mode" key (with any value, including empty string). Used by Resolve to
// decide whether to surface the deprecation warning.
func rawHasModeKey(raw map[string]any) bool {
	if raw == nil {
		return false
	}
	_, present := raw[deprecatedModeKey]
	return present
}
