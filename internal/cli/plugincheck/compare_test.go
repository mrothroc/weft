package plugincheck

import (
	"runtime/debug"
	"testing"
)

func fixture(version string) *debug.BuildInfo {
	return &debug.BuildInfo{Main: debug.Module{Path: "example.test/host", Version: version}}
}
func pluginFixture(version string) *debug.BuildInfo {
	return &debug.BuildInfo{Main: debug.Module{Path: "example.test/plugin", Version: "v9.0.0"}, Deps: []*debug.Module{{Path: "example.test/host", Version: version}}}
}

func TestCompareDirections(t *testing.T) {
	for _, tc := range []struct{ name, host, plugin, outcome, direction string }{
		{"equal", "v1.1.0", "v1.1.0", "MATCH", "equal"},
		{"host_newer", "v1.2.0", "v1.1.0", "DIVERGED", "host_version_higher"},
		{"plugin_newer", "v1.0.0", "v1.1.0", "DIVERGED", "plugin_version_higher"},
		{"pseudo", "v0.0.0-20260918011313-5184168c1aaf", "v0.0.0-20260819093720-7e06504c79e0", "DIVERGED", "host_version_higher"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Compare(fixture(tc.host), pluginFixture(tc.plugin))
			if a.Outcome != tc.outcome || len(a.Rows) != 1 || a.Rows[0].Direction != tc.direction {
				t.Fatalf("comparison envelope: got %+v; want %s/%s", a, tc.outcome, tc.direction)
			}
		})
	}
}
func TestCompareUnknown(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*debug.BuildInfo, *debug.BuildInfo)
	}{
		{"workspace", "host_version_unavailable", func(h, p *debug.BuildInfo) { h.Main.Version = "(devel)" }},
		{"empty_host", "host_version_unavailable", func(h, p *debug.BuildInfo) { h.Main.Version = "" }},
		{"plugin_workspace", "plugin_version_unavailable", func(h, p *debug.BuildInfo) { p.Deps[0].Version = "(devel)" }},
		{"invalid", "module_version_invalid", func(h, p *debug.BuildInfo) { p.Deps[0].Version = "nonsense" }},
		{"host_replace", "local_replacement", func(h, p *debug.BuildInfo) { h.Main.Replace = &debug.Module{Path: "../local"} }},
		{"plugin_replace", "local_replacement", func(h, p *debug.BuildInfo) { p.Deps[0].Replace = &debug.Module{Path: "../local"} }},
		{"host_dirty", "dirty_build", func(h, p *debug.BuildInfo) { h.Settings = []debug.BuildSetting{{Key: "vcs.modified", Value: "true"}} }},
		{"plugin_dirty", "dirty_build", func(h, p *debug.BuildInfo) { p.Settings = []debug.BuildSetting{{Key: "vcs.modified", Value: "true"}} }},
		{"missing_module", "host_module_missing", func(h, p *debug.BuildInfo) { p.Deps[0].Path += "/contract" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, p := fixture("v1.0.0"), pluginFixture("v1.0.0")
			tc.change(h, p)
			a := Compare(h, p)
			if a.Outcome != "UNVERIFIABLE" || len(a.Rows) != 1 || a.Rows[0].Reason != tc.reason {
				t.Fatalf("unknown evidence must not MATCH: %+v; want %s", a, tc.reason)
			}
		})
	}
	for _, tc := range []struct {
		h, p   *debug.BuildInfo
		reason string
	}{{nil, pluginFixture("v1.0.0"), "host_build_info_missing"}, {fixture("v1.0.0"), nil, "plugin_build_info_missing"}, {fixture("v1.0.0"), fixture("v1.0.0"), ""}} {
		a := Compare(tc.h, tc.p)
		if tc.reason != "" && (a.Outcome != "UNVERIFIABLE" || a.Reason != tc.reason) {
			t.Fatalf("missing build info: %+v", a)
		}
	}
	p := pluginFixture("v1.0.0")
	p.Deps[0].Path = "example.test/hostile"
	if a := Compare(fixture("v1.0.0"), p); a.Reason != "no_comparable_modules" {
		t.Fatalf("cross-module comparison: %+v", a)
	}
}
func TestComparePartialEvidence(t *testing.T) {
	h, p := fixture("v1.2.0"), pluginFixture("v1.0.0")
	h.Deps = []*debug.Module{{Path: h.Main.Path + "/contract", Version: "(devel)"}}
	p.Deps = append(p.Deps, &debug.Module{Path: h.Main.Path + "/contract", Version: "v1.0.0"})
	a := Compare(h, p)
	if a.Outcome != "UNVERIFIABLE" || len(a.Rows) != 2 || a.Rows[0].Direction != "host_version_higher" || a.Rows[1].Reason != "host_version_unavailable" {
		t.Fatalf("partial divergence lost or uncertainty passed: %+v", a)
	}
}
