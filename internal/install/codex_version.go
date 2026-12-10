package install

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// codex CLI version detection.
//
// The codex CLI gained native `.agents/skills/<name>/SKILL.md` support
// in rust-v0.94.0 (released 2026-02-02, upstream PR openai/codex#10317:
// "Support loading skills from .agents/skills"). Earlier versions only
// honor user-authored AGENTS.md content, so the marker-block strategy
// introduced in an earlier change remains the fallback.
//
// We detect the installed codex version by shelling out to
// `codex --version` (output observed locally: "codex-cli 0.128.0") and
// gate the native install path on >= 0.94.0. The probe is cached for
// the process lifetime so `weft install --all` doesn't re-shell-out
// per adapter call.

// codexNativeSkillsMinVersion is the earliest codex CLI release that
// reads skills from `.agents/skills/<name>/SKILL.md`. Bump this only
// after verifying upstream behavior at the new version.
//
// Source: https://github.com/openai/codex/releases/tag/rust-v0.94.0
//
//	"feat: Support loading skills from .agents/skills" (#10317)
var codexNativeSkillsMinVersion = codexVersion{Major: 0, Minor: 94, Patch: 0}

// codexVersion is the parsed (major, minor, patch) triple from a codex
// CLI --version output. Pre-release suffixes are dropped; we compare
// triples only.
type codexVersion struct {
	Major int
	Minor int
	Patch int
}

// gte reports whether v is at least other (in normal SemVer ordering).
func (v codexVersion) gte(other codexVersion) bool {
	if v.Major != other.Major {
		return v.Major > other.Major
	}
	if v.Minor != other.Minor {
		return v.Minor > other.Minor
	}
	return v.Patch >= other.Patch
}

// codexVersionProbe is the function used to obtain the raw codex
// --version stdout. The default shells out to `codex --version` with a
// 2-second deadline; tests override this var to inject deterministic
// version strings without invoking the real binary.
var codexVersionProbe = defaultCodexVersionProbe

// codexVersionCache memoizes the probe result for the process lifetime.
// sync.Once guarantees we shell out at most once per process even when
// `--all` invokes the codex adapter multiple times.
var (
	codexVersionCache       codexVersion
	codexVersionCacheParsed bool
	codexVersionCacheOnce   sync.Once
)

// resetCodexVersionCacheForTest clears the memoized probe result. Used
// only by tests that need to flip the version-supported flag mid-run.
func resetCodexVersionCacheForTest() {
	codexVersionCache = codexVersion{}
	codexVersionCacheParsed = false
	codexVersionCacheOnce = sync.Once{}
}

// detectCodexNativeSkillsSupported returns true when the codex CLI on
// this host supports the native `.agents/skills/<name>/SKILL.md`
// layout. False is the safe default — we fall back to the marker-block
// writer when codex is absent, the probe fails, or the version is too
// old.
//
// The result is cached for the process lifetime; first call shells
// out, subsequent calls are O(1).
func detectCodexNativeSkillsSupported() bool {
	codexVersionCacheOnce.Do(func() {
		raw := codexVersionProbe()
		if v, ok := parseCodexVersion(raw); ok {
			codexVersionCache = v
			codexVersionCacheParsed = true
		}
	})
	if !codexVersionCacheParsed {
		return false
	}
	return codexVersionCache.gte(codexNativeSkillsMinVersion)
}

// defaultCodexVersionProbe runs `codex --version` with a 2-second
// deadline. Returns the raw stdout (with trailing newline trimmed) on
// success; returns the empty string on every failure mode (codex not
// on PATH, exec error, timeout) so the caller falls back to the
// marker-block writer.
func defaultCodexVersionProbe() string {
	if _, err := exec.LookPath("codex"); err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "codex", "--version")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// parseCodexVersion extracts a (major, minor, patch) triple from the
// raw output of `codex --version`. Returns ok=false when the input
// does not contain a recognizable dotted-number token.
//
// Recognized forms (informed by the live codex CLI surface):
//
//	"codex-cli 0.128.0"
//	"codex-cli 0.94.0"
//	"0.94.0"            (bare version)
//	"codex 0.128.0\n"   (alternate prefix)
//
// Pre-release suffixes (e.g. "0.130.0-beta1") are tolerated — the
// suffix is dropped and only the major.minor.patch portion is used.
func parseCodexVersion(raw string) (codexVersion, bool) {
	for _, token := range strings.Fields(raw) {
		// Strip any pre-release suffix.
		if idx := strings.IndexAny(token, "-+"); idx > 0 {
			token = token[:idx]
		}
		parts := strings.Split(token, ".")
		if len(parts) < 2 {
			continue
		}
		major, ok1 := atoiNonNeg(parts[0])
		minor, ok2 := atoiNonNeg(parts[1])
		if !ok1 || !ok2 {
			continue
		}
		patch := 0
		if len(parts) >= 3 {
			if v, ok3 := atoiNonNeg(parts[2]); ok3 {
				patch = v
			}
		}
		return codexVersion{Major: major, Minor: minor, Patch: patch}, true
	}
	return codexVersion{}, false
}

// atoiNonNeg parses a non-negative decimal integer. Used by
// parseCodexVersion so a stray non-numeric token (like "codex-cli")
// is rejected without raising a strconv error to the caller.
func atoiNonNeg(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}
