// Package engineenv owns the ambient environment policy for engine processes.
package engineenv

import (
	"fmt"
	"maps"
	"regexp"
	"runtime"
	"slices"
	"strings"
)

var runtimeNames = []string{
	"PATH", "TERM", "LANG", "LC_ALL", "LC_CTYPE", "LC_COLLATE", "LC_MESSAGES",
	"LC_MONETARY", "LC_NUMERIC", "LC_TIME", "LC_ADDRESS", "LC_IDENTIFICATION",
	"LC_MEASUREMENT", "LC_NAME", "LC_PAPER", "LC_TELEPHONE",
}

var providerNames = map[string][]string{
	"codex":    {"OPENAI_API_KEY", "CODEX_API_KEY"},
	"claude":   {"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"},
	"opencode": {"OPENCODE_API_KEY"},
}

var reservedNames = map[string]bool{
	"GH_TOKEN": true, "GH_ENTERPRISE_TOKEN": true, "GITHUB_TOKEN": true, "GITHUB_ENTERPRISE_TOKEN": true,
	"GITLAB_TOKEN": true, "GL_TOKEN": true, "GITEA_TOKEN": true,
	"BITBUCKET_ACCESS_TOKEN": true, "BITBUCKET_APP_PASSWORD": true,
	"GIT_TOKEN": true, "GIT_ASKPASS": true, "SSH_ASKPASS": true, "SSH_ASKPASS_REQUIRE": true,
	"SSH_AUTH_SOCK": true, "SSH_AGENT_PID": true, "GIT_SSH": true, "GIT_SSH_COMMAND": true,
	"GIT_CONFIG_COUNT": true, "GIT_CONFIG_PARAMETERS": true,
	"GH_CONFIG_DIR": true, "GCM_CREDENTIAL_STORE": true, "NETRC": true,
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_COMMON_DIR": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_NAMESPACE": true, "GIT_CEILING_DIRECTORIES": true,
	"GIT_DISCOVERY_ACROSS_FILESYSTEM": true, "GIT_IMPLICIT_WORK_TREE": true,
}

var portableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func canonicalName(name, platform string) string {
	if platform == "windows" {
		return strings.ToUpper(name)
	}
	return name
}

func reserved(name string) bool {
	return reservedNames[name] || strings.HasPrefix(name, "WEFT_") ||
		strings.HasPrefix(name, "GIT_CONFIG_KEY_") || strings.HasPrefix(name, "GIT_CONFIG_VALUE_")
}

// ValidateAllowlist validates operator-authored variable names for this host.
func ValidateAllowlist(names []string) error { return validateAllowlist(names, runtime.GOOS) }

func validateAllowlist(names []string, platform string) error {
	seen := make(map[string]bool, len(names))
	for i, name := range names {
		if !portableName.MatchString(name) {
			return fmt.Errorf("env_allowlist entry %d must be a portable environment variable name", i+1)
		}
		key := canonicalName(name, platform)
		if reserved(key) {
			return fmt.Errorf("env_allowlist contains reserved name %q", name)
		}
		if seen[key] {
			return fmt.Errorf("env_allowlist contains duplicate name %q", name)
		}
		seen[key] = true
	}
	return nil
}

func platformRuntimeNames(platform string) []string {
	if platform == "windows" {
		return append(slices.Clone(runtimeNames), "SystemRoot", "TEMP", "TMP")
	}
	return append(slices.Clone(runtimeNames), "TMPDIR")
}

// RuntimeEnv selects process startup inputs for host-side metadata probes.
func RuntimeEnv(inherited []string) []string {
	return selectNames(inherited, platformRuntimeNames(runtime.GOOS), runtime.GOOS)
}

// SelectEngineEnv applies the named executor's replacement profile or the
// adapter defaults. Nil selects defaults and a non-nil empty list selects zero.
func SelectEngineEnv(inherited []string, adapter string, names []string) ([]string, error) {
	return selectEngineEnv(inherited, adapter, names, runtime.GOOS)
}

func selectEngineEnv(inherited []string, adapter string, names []string, platform string) ([]string, error) {
	if names != nil && len(names) == 0 {
		return []string{}, nil
	}
	if err := validateAllowlist(names, platform); err != nil {
		return nil, err
	}
	if names == nil {
		names = append(platformRuntimeNames(platform), providerNames[adapter]...)
	}
	home := "HOME"
	if platform == "windows" {
		home = "USERPROFILE"
	}
	return selectNames(inherited, append(slices.Clone(names), home), platform), nil
}

// Project selects an exact set of names from an already admitted environment.
func Project(env, names []string) []string { return selectNames(env, names, runtime.GOOS) }

func selectNames(env, names []string, platform string) []string {
	keys := make(map[string]bool, len(names))
	for _, name := range names {
		keys[canonicalName(name, platform)] = true
	}
	selected := make(map[string]string, len(names))
	for _, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		key := canonicalName(name, platform)
		if ok && keys[key] {
			selected[key] = entry
		}
	}
	return sortedEntries(selected)
}

// Overlay assembles the complete process environment, with host-owned entries
// winning over ambient names after platform normalization.
func Overlay(base, owned []string) []string {
	selected := make(map[string]string, len(base)+len(owned))
	for _, entries := range [][]string{base, owned} {
		for _, entry := range entries {
			name, _, ok := strings.Cut(entry, "=")
			if ok {
				selected[canonicalName(name, runtime.GOOS)] = entry
			}
		}
	}
	return sortedEntries(selected)
}

func sortedEntries(selected map[string]string) []string {
	result := make([]string, 0, len(selected))
	for _, key := range slices.Sorted(maps.Keys(selected)) {
		result = append(result, selected[key])
	}
	return result
}
