// Package plugincheck assesses declared module alignment, not compatibility.
package plugincheck

import (
	"runtime/debug"
	"sort"
	"strings"

	"golang.org/x/mod/semver"

	"wefthq.dev/weft/internal/freshness"
)

// DisableDiagnostics disables automatic failure diagnostics, never explicit checks.
const DisableDiagnostics = "WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS"

// Outcomes emitted by Compare and Unknown. PLUGIN_ABSENT and NOT_APPLICABLE are
// emitted only by internal/cli and are not declared here.
const (
	OutcomeMatch        = "MATCH"
	OutcomeDiverged     = "DIVERGED"
	OutcomeUnverifiable = "UNVERIFIABLE"
)

type Row struct {
	Module        string `json:"module"`
	HostVersion   string `json:"host_version"`
	PluginVersion string `json:"plugin_version"`
	Direction     string `json:"direction"`
	Reason        string `json:"reason"`
}

type Assessment struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
	Rows    []Row  `json:"modules"`
}

func Unknown(reason string) Assessment {
	return Assessment{Outcome: OutcomeUnverifiable, Reason: reason, Rows: []Row{}}
}

// Compare uses only same-module declarations. Missing VCS stamps are not a
// failure here: this is not a check against a source checkout.
func Compare(host, other *debug.BuildInfo) Assessment {
	if host == nil || host.Main.Path == "" {
		return Unknown(ReasonHostBuildInfoMissing)
	}
	if other == nil {
		return Unknown(ReasonPluginBuildInfoMissing)
	}
	h := modules(host)
	a := Assessment{Outcome: OutcomeMatch, Rows: []Row{}}
	for path, pm := range modules(other) {
		if path != host.Main.Path && !strings.HasPrefix(path, host.Main.Path+"/") {
			continue
		}
		hm, ok := h[path]
		row := Row{Module: path, PluginVersion: pm.Version}
		if ok {
			row.HostVersion = hm.Version
		}
		switch {
		case !ok:
			row.Reason = ReasonHostModuleMissing
		case dirty(host) || dirty(other):
			// Shared with the MCP daemon's stale-binary guard: same proposition
			// (the build reports a modified VCS tree), same vcs.modified setting.
			row.Reason = string(freshness.ReasonDirtyBuild)
		case hm.Replace != nil || pm.Replace != nil:
			row.Reason = ReasonLocalReplacement
		case hm.Version == "" || hm.Version == "(devel)":
			row.Reason = ReasonHostVersionUnavailable
		case pm.Version == "" || pm.Version == "(devel)":
			row.Reason = ReasonPluginVersionUnavailable
		case !semver.IsValid(hm.Version) || !semver.IsValid(pm.Version):
			row.Reason = ReasonModuleVersionInvalid
		default:
			// Version divergence is diagnostic, not a compatibility predicate. Never
			// block a working command on it. Missing evidence is UNVERIFIABLE, never
			// MATCH; explicit checks return nonzero, automatic diagnostics preserve
			// the original failure. WEFT_CLI_DISABLE_PLUGIN_SKEW_DIAGNOSTICS=1 disables
			// only automatic diagnostics. Equality certifies declared alignment only,
			// not wire compatibility or auth health.
			switch semver.Compare(hm.Version, pm.Version) {
			case -1:
				row.Direction = "plugin_version_higher"
			case 1:
				row.Direction = "host_version_higher"
			default:
				row.Direction = "equal"
			}
		}
		if row.Reason != "" {
			row.Direction = "unverifiable"
			a.Outcome = OutcomeUnverifiable
		} else if row.Direction != "equal" && a.Outcome != OutcomeUnverifiable {
			a.Outcome = OutcomeDiverged
		}
		a.Rows = append(a.Rows, row)
	}
	if len(a.Rows) == 0 {
		return Unknown(ReasonNoComparableModules)
	}
	sort.Slice(a.Rows, func(i, j int) bool { return a.Rows[i].Module < a.Rows[j].Module })
	return a
}

func modules(info *debug.BuildInfo) map[string]debug.Module {
	out := map[string]debug.Module{info.Main.Path: info.Main}
	for _, m := range info.Deps {
		if m != nil {
			out[m.Path] = *m
		}
	}
	return out
}
func dirty(info *debug.BuildInfo) bool {
	for _, s := range info.Settings {
		if s.Key == "vcs.modified" && s.Value == "true" {
			return true
		}
	}
	return false
}
