package engineenv

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin"
)

func TestRuntimeAllowlistByPlatform(t *testing.T) {
	common := []string{
		"LANG=C", "LC_ALL=C", "LC_CTYPE=C", "LC_COLLATE=C", "LC_MESSAGES=C",
		"LC_MONETARY=C", "LC_NUMERIC=C", "LC_TIME=C", "LC_ADDRESS=C",
		"LC_IDENTIFICATION=C", "LC_MEASUREMENT=C", "LC_NAME=C", "LC_PAPER=C",
		"LC_TELEPHONE=C", "TERM=",
	}
	for _, tc := range []struct {
		os   string
		want []string
		drop []string
	}{
		{"linux", []string{"PATH=/bin", "TMPDIR=/tmp", "HOME=/native"}, []string{"Path=/other", "SystemRoot=C:/Windows", "TMP=C:/tmp", "TEMP=C:/tmp", "USERPROFILE=C:/native"}},
		{"windows", []string{"Path=C:/bin", "SystemRoot=C:/Windows", "TEMP=C:/temp", "TMP=C:/tmp", "USERPROFILE=C:/native"}, []string{"TMPDIR=/tmp", "HOME=/native"}},
	} {
		t.Run(tc.os, func(t *testing.T) {
			want := append(slices.Clone(common), tc.want...)
			inherited := append(slices.Clone(want), tc.drop...)
			inherited = append(inherited, "LC_VENDOR_TEST=unexpected", "OTHER=unexpected")
			got, err := selectEngineEnv(inherited, "stdio", nil, tc.os)
			if err != nil {
				t.Fatal(err)
			}
			assertSelectedEnv(t, got, want, tc.os)
		})
	}
	inherited := []string{"PATH=stale", "Path=C:/bin", "token_alias=", "USERPROFILE=C:/native"}
	got, err := selectEngineEnv(inherited, "stdio", []string{"PATH", "TOKEN_ALIAS"}, "windows")
	if err != nil {
		t.Fatal(err)
	}
	assertSelectedEnv(t, got, []string{"Path=C:/bin", "token_alias=", "USERPROFILE=C:/native"}, "windows")
	for _, invalid := range [][]string{{"Path", "PATH"}, {"weft_api_token"}, {"gIt_cOnFiG_vAlUe_1"}, {"Gh_Token"}, {"GIT_dir"}} {
		if err := validateAllowlist(invalid, "windows"); err == nil {
			t.Errorf("accepted reserved or duplicate Windows name in %q", invalid)
		}
	}
}

func TestProviderDefaultsByAdapter(t *testing.T) {
	providerEnv := []string{
		"OPENAI_API_KEY=fixture-openai", "CODEX_API_KEY=fixture-codex",
		"ANTHROPIC_API_KEY=fixture-anthropic", "ANTHROPIC_AUTH_TOKEN=fixture-auth",
		"CLAUDE_CODE_OAUTH_TOKEN=fixture-oauth", "OPENCODE_API_KEY=fixture-opencode",
		"GEMINI_API_KEY=fixture-external",
	}
	inherited := append([]string{"PATH=/bin", "HOME=/native"}, providerEnv...)
	for _, k := range plugin.CredentialEnvKeys() {
		inherited = append(inherited, k+"=fixture-weft")
	}
	for _, tc := range []struct {
		kind string
		want []string
	}{
		{"codex", providerEnv[:2]},
		{"claude", providerEnv[2:5]},
		{"opencode", providerEnv[5:6]},
		{"pi", nil},
		{"stdio", nil},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			got, err := selectEngineEnv(inherited, tc.kind, nil, "linux")
			if err != nil {
				t.Fatal(err)
			}
			assertSelectedEnv(t, got, append([]string{"PATH=/bin", "HOME=/native"}, tc.want...), "linux")
		})
	}
	got, err := selectEngineEnv(inherited, "pi", []string{"PATH", "GEMINI_API_KEY"}, "linux")
	if err != nil {
		t.Fatal(err)
	}
	assertSelectedEnv(t, got, []string{"PATH=/bin", "HOME=/native", "GEMINI_API_KEY=fixture-external"}, "linux")
	got, err = selectEngineEnv(inherited, "codex", []string{}, "linux")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatal("explicit empty profile did not return a non-nil zero-entry selection")
	}
}

func TestGitAndXDGEnvironmentRequiresOptIn(t *testing.T) {
	names := []string{
		"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR",
		"GIT_CONFIG", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM",
	}
	runtimeEnv := []string{"PATH=/bin", "TMPDIR=/tmp", "HOME=/native"}
	inherited := slices.Clone(runtimeEnv)
	for _, name := range names {
		value := "/fixture/" + name
		if name == "GIT_CONFIG_NOSYSTEM" {
			value = "1"
		}
		inherited = append(inherited, name+"="+value)
	}
	got, err := selectEngineEnv(inherited, "stdio", nil, "linux")
	if err != nil {
		t.Fatal(err)
	}
	assertSelectedEnv(t, got, runtimeEnv, "linux")
	got, err = selectEngineEnv(inherited, "stdio", append([]string{"PATH", "TMPDIR"}, names...), "linux")
	if err != nil {
		t.Fatal(err)
	}
	assertSelectedEnv(t, got, inherited, "linux")
}

func assertSelectedEnv(t *testing.T, got, want []string, platform string) {
	t.Helper()
	toMap := func(entries []string) map[string]string {
		out := make(map[string]string, len(entries))
		for _, entry := range entries {
			key, value, ok := strings.Cut(entry, "=")
			if !ok {
				t.Fatalf("bad entry %q", entry)
			}
			if platform == "windows" {
				key = strings.ToUpper(key)
			}
			out[key] = value
		}
		return out
	}
	actual, expected := toMap(got), toMap(want)
	if len(got) != len(actual) || !maps.Equal(actual, expected) {
		t.Fatalf("selected %q, want %q", got, want)
	}
}
