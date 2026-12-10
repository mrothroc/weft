package install

import (
	"testing"
)

// TestParseCodexVersion covers the practical surface of `codex --version`
// outputs, including pre-release suffixes and edge cases (bare versions,
// garbage inputs, empty strings).
func TestParseCodexVersion(t *testing.T) {
	cases := []struct {
		in       string
		wantOK   bool
		wantVer  codexVersion
		wantSupp bool // does this version support native skills?
	}{
		{in: "codex-cli 0.128.0", wantOK: true, wantVer: codexVersion{0, 128, 0}, wantSupp: true},
		{in: "codex-cli 0.94.0", wantOK: true, wantVer: codexVersion{0, 94, 0}, wantSupp: true},
		{in: "codex-cli 0.94.1", wantOK: true, wantVer: codexVersion{0, 94, 1}, wantSupp: true},
		{in: "codex-cli 0.93.0", wantOK: true, wantVer: codexVersion{0, 93, 0}, wantSupp: false},
		{in: "codex-cli 0.69.0", wantOK: true, wantVer: codexVersion{0, 69, 0}, wantSupp: false},
		{in: "0.128.0\n", wantOK: true, wantVer: codexVersion{0, 128, 0}, wantSupp: true},
		{in: "codex 0.130.0", wantOK: true, wantVer: codexVersion{0, 130, 0}, wantSupp: true},
		{in: "codex-cli 0.95.0-beta1", wantOK: true, wantVer: codexVersion{0, 95, 0}, wantSupp: true},
		{in: "codex-cli 1.0", wantOK: true, wantVer: codexVersion{1, 0, 0}, wantSupp: true},
		{in: "", wantOK: false},
		{in: "codex-cli unknown", wantOK: false},
		{in: "garbage", wantOK: false},
		{in: "v1", wantOK: false}, // single-segment, no minor
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got, ok := parseCodexVersion(tc.in)
			if ok != tc.wantOK {
				t.Fatalf("parseCodexVersion(%q) ok = %v, want %v", tc.in, ok, tc.wantOK)
			}
			if !tc.wantOK {
				return
			}
			if got != tc.wantVer {
				t.Errorf("parseCodexVersion(%q) = %+v, want %+v", tc.in, got, tc.wantVer)
			}
			if got.gte(codexNativeSkillsMinVersion) != tc.wantSupp {
				t.Errorf("parseCodexVersion(%q).gte(min) = %v, want %v", tc.in, got.gte(codexNativeSkillsMinVersion), tc.wantSupp)
			}
		})
	}
}

// TestDetectCodexNativeSkillsSupported_Caches asserts the probe is run
// at most once per process lifetime — a sync.Once guarantee that lets
// `weft install --all` re-enter the codex adapter without re-shelling.
func TestDetectCodexNativeSkillsSupported_Caches(t *testing.T) {
	resetCodexVersionCacheForTest()
	t.Cleanup(resetCodexVersionCacheForTest)

	calls := 0
	prevProbe := codexVersionProbe
	codexVersionProbe = func() string {
		calls++
		return "codex-cli 0.128.0"
	}
	t.Cleanup(func() { codexVersionProbe = prevProbe })

	// Multiple invocations should call the probe exactly once.
	for i := 0; i < 5; i++ {
		if !detectCodexNativeSkillsSupported() {
			t.Fatalf("expected supported=true for 0.128.0")
		}
	}
	if calls != 1 {
		t.Errorf("probe called %d times, want exactly 1", calls)
	}
}

// TestDetectCodexNativeSkillsSupported_FallbackOnFailure verifies every
// failure mode (probe returns empty, garbage) results in
// supported=false — the safe default that keeps the marker-block path
// active.
func TestDetectCodexNativeSkillsSupported_FallbackOnFailure(t *testing.T) {
	cases := []struct {
		name  string
		probe string
	}{
		{name: "probe-empty", probe: ""},
		{name: "probe-garbage", probe: "not a version"},
		{name: "probe-too-old", probe: "codex-cli 0.93.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resetCodexVersionCacheForTest()
			prev := codexVersionProbe
			codexVersionProbe = func() string { return tc.probe }
			t.Cleanup(func() { codexVersionProbe = prev })

			if detectCodexNativeSkillsSupported() {
				t.Errorf("expected supported=false for %q", tc.probe)
			}
		})
	}
}

// TestDetectCodexNativeSkillsSupported_Version094 asserts the cutoff is
// exactly 0.94.0 (the upstream release that introduced
// `.agents/skills/<name>/SKILL.md` reading). Any drift here either
// breaks compatibility or stops gating on a still-unsupported version.
func TestDetectCodexNativeSkillsSupported_Version094(t *testing.T) {
	if codexNativeSkillsMinVersion != (codexVersion{0, 94, 0}) {
		t.Fatalf("min version = %+v, want 0.94.0 (rust-v0.94.0, openai/codex#10317)", codexNativeSkillsMinVersion)
	}
}
