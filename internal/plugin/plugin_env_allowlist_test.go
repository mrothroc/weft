package plugin

import (
	"bytes"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"testing"
)

func TestPluginEnvAllowlist_ContainsInfraKeysExcludesCredentials(t *testing.T) {
	if !PluginEnvAllowlistSet["PATH"] {
		t.Fatal("allowlist must contain PATH")
	}
	if !PluginEnvAllowlistSet["HOME"] {
		t.Fatal("allowlist must contain HOME")
	}
	// Credentials must NEVER be in the ambient allowlist; they reach plugins
	// only via explicit injection gated by consumes_credentials.
	for _, cred := range []string{
		"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN",
		"WEFT_API_KEY", "WEFT_TENANT_ID",
	} {
		if PluginEnvAllowlistSet[cred] {
			t.Fatalf("credential key %q must not be in the ambient allowlist", cred)
		}
	}
	// Host-injected neutral keys are layered on top via SetEnv, not inherited
	// from the ambient allowlist.
	for _, injected := range []string{"WEFT_PROJECT_ROOT", "WEFT_DB", "WEFT_PLUGIN_CONFIG"} {
		if PluginEnvAllowlistSet[injected] {
			t.Fatalf("injected key %q must not be in the ambient allowlist", injected)
		}
	}
}

func TestPluginEnvAllowlist_AuthorityRoot(t *testing.T) {
	const override = "WEFT_ADHOC_AUTHORITY_ROOT=/private/issuer keys=here"
	for _, want := range [][]string{nil, {override}} {
		env := append([]string{"WEFT_API_TOKEN=secret", "UNRELATED=value"}, want...)
		kept, dropped := filterEnvByAllowlist(env, PluginEnvAllowlistSet)
		if !slices.Equal(kept, want) || !slices.Equal(dropped, []string{"WEFT_API_TOKEN", "UNRELATED"}) {
			t.Fatalf("unexpected authority override filtering: kept %v, dropped %v", envKeysOnly(kept), dropped)
		}
	}
}

// TestPluginEnvAllowlist_ContainsReviewMaxBytesOverride pins the operator-facing
// review-size override onto the ambient allowlist. weft-local's reviewbudget
// reads WEFT_REVIEW_MAX_BYTES from its own process environment; an allowlist
// omission silently drops the documented override at every plugin spawn.
func TestPluginEnvAllowlist_ContainsReviewMaxBytesOverride(t *testing.T) {
	const key = "WEFT_REVIEW_MAX_BYTES"
	if !PluginEnvAllowlistSet[key] {
		t.Fatalf("allowlist must contain %s so an operator's review-size override reaches weft-local", key)
	}
	// The audit derives its dropped list from this same filter, so a kept entry
	// here proves the override is no longer reported as dropped.
	kept, dropped := filterEnvByAllowlist([]string{key + "=1048576"}, PluginEnvAllowlistSet)
	if len(kept) != 1 || len(dropped) != 0 {
		t.Fatalf("allowlist dropped %s: kept=%v dropped=%v", key, kept, dropped)
	}
}

func TestPluginEnvAllowlist_SetMatchesList(t *testing.T) {
	if len(PluginEnvAllowlist) != len(PluginEnvAllowlistSet) {
		t.Fatalf("allowlist slice (%d) and set (%d) sizes differ", len(PluginEnvAllowlist), len(PluginEnvAllowlistSet))
	}
	for _, k := range PluginEnvAllowlist {
		if !PluginEnvAllowlistSet[k] {
			t.Fatalf("key %q in slice missing from set", k)
		}
	}
	// Slice must be sorted for deterministic audit output.
	if !sort.StringsAreSorted(PluginEnvAllowlist) {
		t.Fatal("PluginEnvAllowlist must be sorted")
	}
}

func TestFilterEnvByAllowlist(t *testing.T) {
	in := []string{
		"PATH=/usr/bin",
		"HOME=/home/x",
		"WEFT_LEAK_PROBE=secret",
		"WEFT_API_TOKEN=tok",
		"MALFORMED_NO_EQUALS",
	}
	kept, dropped := filterEnvByAllowlist(in, PluginEnvAllowlistSet)

	keptKeys := envKeysOf(kept)
	if !containsString(keptKeys, "PATH") || !containsString(keptKeys, "HOME") {
		t.Fatalf("kept must include PATH and HOME, got %v", keptKeys)
	}
	if containsString(keptKeys, "WEFT_LEAK_PROBE") {
		t.Fatalf("kept must not include non-allowlisted WEFT_LEAK_PROBE, got %v", keptKeys)
	}
	if containsString(keptKeys, "WEFT_API_TOKEN") {
		t.Fatalf("kept must not include credential WEFT_API_TOKEN, got %v", keptKeys)
	}
	if !containsString(dropped, "WEFT_LEAK_PROBE") {
		t.Fatalf("dropped must include WEFT_LEAK_PROBE, got %v", dropped)
	}
	if !containsString(dropped, "WEFT_API_TOKEN") {
		t.Fatalf("dropped must include WEFT_API_TOKEN, got %v", dropped)
	}
	// Malformed entries (no '=') are not credentials/keys we track; they must
	// not crash and must not be reported as a dropped key with a bogus name.
	if containsString(dropped, "MALFORMED_NO_EQUALS") {
		t.Fatalf("malformed entry should be dropped silently, not named: %v", dropped)
	}
}

func TestResolvePluginEnvMode(t *testing.T) {
	cases := map[string]PluginEnvMode{
		"":        EnvModeEnforce, // empty/unset defaults to enforce
		"observe": EnvModeObserve,
		"OBSERVE": EnvModeObserve,
		"enforce": EnvModeEnforce,
		"ENFORCE": EnvModeEnforce,
		"garbage": EnvModeEnforce, // unknown falls back to enforce
	}
	for raw, want := range cases {
		t.Setenv(envModeVar, raw)
		if got := ResolvePluginEnvMode(); got != want {
			t.Fatalf("ResolvePluginEnvMode(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestPluginEnvDefaultIsEnforce(t *testing.T) {
	var m PluginEnvMode
	if m != EnvModeEnforce {
		t.Fatalf("zero-value PluginEnvMode = %v, want %v", m, EnvModeEnforce)
	}
	if got := EnvModeEnforce.String(); got != "enforce" {
		t.Fatalf("EnvModeEnforce.String() = %q, want enforce", got)
	}

	t.Setenv(envModeVar, "")
	if got := ResolvePluginEnvMode(); got != EnvModeEnforce {
		t.Fatalf("ResolvePluginEnvMode() with %s unset = %v, want %v", envModeVar, got, EnvModeEnforce)
	}
}

func TestAuditPluginEnv_LogsKeyNamesOnly(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prev)

	auditPluginEnv("my-plugin", EnvModeObserve, []string{"PATH"}, []string{"WEFT_LEAK_PROBE"})

	out := buf.String()
	if !strings.Contains(out, "plugin env audit") {
		t.Fatalf("audit log missing message: %s", out)
	}
	if !strings.Contains(out, "my-plugin") {
		t.Fatalf("audit log missing plugin name: %s", out)
	}
	if !strings.Contains(out, "WEFT_LEAK_PROBE") {
		t.Fatalf("audit log missing dropped key name: %s", out)
	}
	// Must never log a value (only key names). The probe value is "secret" in
	// the spawn tests; ensure auditPluginEnv itself never receives/logs values.
	if strings.Contains(out, "=secret") || strings.Contains(out, "secret") {
		t.Fatalf("audit log must not contain env values: %s", out)
	}
}

func envKeysOf(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if i := strings.IndexByte(kv, '='); i >= 0 {
			out = append(out, kv[:i])
		}
	}
	return out
}

func TestCanonicalEnvKey(t *testing.T) {
	// On the test platform (POSIX in CI) keys are returned unchanged; on
	// Windows they are upper-cased. Assert the invariant that an allowlisted
	// key resolves regardless of platform when already canonical.
	if got := canonicalEnvKey("PATH"); got != "PATH" {
		t.Fatalf("canonicalEnvKey(PATH) = %q, want PATH", got)
	}
}

func TestRemoveEnvKey_StripsCredential(t *testing.T) {
	env := []string{"PATH=/bin", "WEFT_API_TOKEN=tok", "HOME=/h"}
	out := removeEnvKey(env, "WEFT_API_TOKEN")
	for _, kv := range out {
		if strings.HasPrefix(kv, "WEFT_API_TOKEN=") {
			t.Fatalf("WEFT_API_TOKEN not stripped: %v", out)
		}
	}
	if len(out) != 2 {
		t.Fatalf("expected 2 entries after strip, got %v", out)
	}
}
