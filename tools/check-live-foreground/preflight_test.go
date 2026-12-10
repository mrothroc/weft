//go:build darwin || linux

package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor/executortest"
)

func TestPreflightWithFixtureBinaries(t *testing.T) {
	const leak = "account-canary@example.invalid secret-canary"
	for _, tc := range []struct {
		name   string
		engine string
		script string
		want   check
		field  func(enginePreflight) check
	}{
		{"missing", "pi", "", check{absent, "cli_absent"}, func(e enginePreflight) check { return e.Binary.check }},
		{"pig_only", "pig", "exit 99", check{absent, "cli_absent"}, func(e enginePreflight) check { return e.Binary.check }},
		{"old_codex", "codex", `if [ "$1" = --version ]; then echo 'codex-cli 0.171.0'; fi`, check{absent, "below_minimum"}, func(e enginePreflight) check { return e.Minimum.check }},
		{"malformed_version", "codex", "echo '" + leak + "'", check{unverified, "malformed_version"}, func(e enginePreflight) check { return e.Version.check }},
		{"version_timeout", "pi", "exec /bin/sleep 20", check{unverified, "version_probe_timeout"}, func(e enginePreflight) check { return e.Version.check }},
		{"claude_logged_out", "claude", claudeFixture(`{"loggedIn":false,"authMethod":"none","email":"`+leak+`"}`, 1), check{absent, "logged_out"}, func(e enginePreflight) check { return e.Credentials.check }},
		{"claude_invalid", "claude", claudeFixture(leak, 0), check{unverified, "auth_status_unconfirmed"}, func(e enginePreflight) check { return e.Credentials.check }},
		{"claude_unlisted_method", "claude", claudeFixture(`{"loggedIn":true,"authMethod":"`+leak+`"}`, 0), check{unverified, "auth_status_unconfirmed"}, func(e enginePreflight) check { return e.Credentials.check }},
		{"claude_ready", "claude", claudeFixture(`{"loggedIn":true,"authMethod":"claude.ai","email":"`+leak+`"}`, 0), check{ready, "logged_in"}, func(e enginePreflight) check { return e.Credentials.check }},
		{"codex_nonzero", "codex", codexFixture(leak, "exit 1"), check{unverified, "login_status_unconfirmed"}, func(e enginePreflight) check { return e.Credentials.check }},
		{"codex_ready", "codex", codexFixture(leak, "exit 0"), check{ready, "login_status_ok"}, func(e enginePreflight) check { return e.Credentials.check }},
		{"pi_no_auth_probe", "pi", "echo '0.52.0'", check{unverified, "no_supported_safe_probe"}, func(e enginePreflight) check { return e.Credentials.check }},
		{"opencode_no_auth_probe", "opencode", "echo '1.2.3'", check{unverified, "no_supported_safe_probe"}, func(e enginePreflight) check { return e.Credentials.check }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("PATH", bin)
			t.Setenv("ANTHROPIC_API_KEY", "env-canary")
			t.Setenv("OPENAI_API_KEY", "env-canary")
			if tc.script != "" {
				executortest.WriteFakeExecutable(t, filepath.Join(bin, tc.engine), "#!/bin/sh\n"+tc.script+"\n")
			}
			name := tc.engine
			if name == "pig" {
				name = "pi"
			}
			plan := launchPlan{"fixture-claude", "fixture-codex", time.Minute}
			report := preflight(t.Context(), plan, 350*time.Millisecond)
			if len(report.Engines) != 4 {
				t.Fatalf("engines=%d", len(report.Engines))
			}
			found := false
			for _, row := range report.Engines {
				if row.Engine == name {
					found = true
					if got := tc.field(row); got != tc.want {
						t.Fatalf("%s: got %+v, want %+v", name, got, tc.want)
					}
					if (tc.name == "pig_only" || tc.name == "missing") && row.blockedBy() != "cli_absent" {
						t.Fatal("missing executable was admitted")
					}
				}
			}
			if !found {
				t.Fatalf("%s row missing", name)
			}
			var output bytes.Buffer
			err := run(t.Context(), []string{"preflight", "--claude-model", plan.claudeModel, "--codex-model", plan.codexModel}, &output)
			if err != nil {
				t.Fatal(err)
			}
			for _, canary := range []string{"account-canary", "secret-canary", "env-canary"} {
				if strings.Contains(output.String(), canary) {
					t.Fatal("preflight leaked subprocess or environment text")
				}
			}
		})
	}
}

func claudeFixture(reply string, exit int) string {
	code := "0"
	if exit == 1 {
		code = "1"
	}
	return `case "$*" in
  --version) echo '2.1.318 (Claude Code)' ;;
  'auth status --json') echo '` + reply + `'; exit ` + code + ` ;;
  *) exit 99 ;;
esac`
}

func codexFixture(text, exit string) string {
	return `case "$*" in
  --version) echo 'codex-cli 0.172.0' ;;
  'login status') echo '` + text + `'; echo '` + text + `' >&2; ` + exit + ` ;;
  *) exit 99 ;;
esac`
}
