package executor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

const hybridTestSecret = "opaque-fixture-only-value"
const hybridTestGuidance = "Configure a credential helper for this remote in the operator's global or system Git configuration and verify that it can read the remote noninteractively."

func TestEffectCredentialBundledInventory(t *testing.T) {
	dir := t.TempDir()
	usr := filepath.Join(dir, "Tools.app", "Contents", "Developer", "usr")
	origin := "file:" + filepath.Join(usr, "share", "git-core", "gitconfig")
	execPath := filepath.Join(usr, "libexec", "git-core")
	if got := effectAppleConfigOrigin(execPath); got != origin {
		t.Fatalf("bundled config origin = %q, want %q", got, origin)
	}
	cli := filepath.Join(dir, "CommandLineTools", "usr")
	if got := effectAppleConfigOrigin(filepath.Join(cli, "libexec", "git-core")); got != "file:"+filepath.Join(cli, "share", "git-core", "gitconfig") {
		t.Fatalf("standalone tools config origin = %q", got)
	}
	if effectAppleConfigOrigin(filepath.Join(dir, "usr", "libexec", "git-core")) != "" {
		t.Fatal("unattributable exec path accepted")
	}
	vendor := "unknown\x00" + origin + "\x00credential.helper\nosxkeychain\x00" +
		"unknown\x00" + origin + "\x00init.defaultbranch\nmain\x00"
	system := "system\x00file:fixture-system\x00credential.helper\nsys-fixture\x00"
	global := "global\x00file:fixture-global\x00credential.helper\nglobal-fixture\x00"
	rows, ok := parseEffectCredentialConfig(vendor+system+global, origin)
	want := []effectCredentialEntry{
		{scope: effectAppleSystemScope, origin: origin, key: "credential.helper", value: "osxkeychain", hasValue: true},
		{scope: effectAppleSystemScope, origin: origin, key: "init.defaultbranch", value: "main", hasValue: true},
		{scope: "system", key: "credential.helper", value: "sys-fixture", hasValue: true},
		{scope: "global", key: "credential.helper", value: "global-fixture", hasValue: true},
	}
	if !ok || !slices.Equal(rows, want) || !rows[0].shimEligible() {
		t.Fatalf("unexpected bundled/system/global inventory: %+v (valid=%t)", rows, ok)
	}
	markers := slices.Clone(rows)
	markers[0].value = "fixture-marker"
	projected := effectProfileEntries(markers)
	want = append([]effectCredentialEntry{
		{scope: "system", key: "credential.helper", hasValue: true},
		{scope: "system", key: "credential.helper", value: "fixture-marker", hasValue: true},
	}, want[2:]...)
	if !slices.Equal(projected, want) {
		t.Fatalf("unexpected reset/replay projection: %+v", projected)
	}
	for _, tc := range []struct{ name, wire, origin string }{
		{"unattributed", vendor + system + global, ""},
		{"other-origin", strings.Replace(vendor, origin, "file:"+filepath.Join(dir, "other", "gitconfig"), 1) + system + global, origin},
		{"late-layer", system + vendor + global, origin},
		{"unproven-credential-context", strings.Replace(vendor, "init.defaultbranch\nmain", "credential.username\nfixture", 1) + system + global, origin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := parseEffectCredentialConfig(tc.wire, tc.origin); ok {
				t.Fatal("unsupported inventory accepted")
			}
		})
	}
}

func isolateHybridGit(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		t.Setenv(key, "")
	}
}

func TestEffectCredentialProtocolWithoutNetwork(t *testing.T) {
	for _, tc := range []struct {
		name, mode, want string
		inline           bool
	}{
		{"success", "accept", "get\nstore\n", false},
		{"rejection", "reject", "get\n", false},
		{"inline", "reject", "get\nerase\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHybridGit(t)
			source := baselineSource(t)
			dir := t.TempDir()
			log := filepath.Join(dir, "actions")
			sentinel := filepath.Join(dir, "secret")
			mode := filepath.Join(dir, "mode")
			baselineWrite(t, sentinel, []byte(hybridTestSecret+"\n"), 0600)
			baselineWrite(t, mode, []byte(tc.mode), 0600)
			helper := filepath.Join(dir, "helper")
			baselineWrite(t, helper, []byte(fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$1" >> %s
cat >/dev/null
if [ "$1" = get ]; then
  printf 'username=fixture\npassword='
  cat %s
fi
`, shellQuoteForHybridTest(log), shellQuoteForHybridTest(sentinel))), 0700)
			config := filepath.Join(dir, "config")
			value := helper
			if tc.inline {
				value = "!" + shellQuoteForHybridTest(helper)
			}
			baselineGit(t, source, "config", "--file", config, "credential.helper", value)
			t.Setenv("GIT_CONFIG_GLOBAL", config)
			destination := "https://example.invalid/private.git"
			baselineGit(t, source, "remote", "add", "origin", destination)
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			oid := baselineGit(t, source, "rev-parse", "HEAD")
			installHybridGitTestWrapper(t, git, fmt.Sprintf(`
secret_file=%s
if printf '%%s\n' "$@" | grep -F -f "$secret_file" >/dev/null || env | grep -F -f "$secret_file" >/dev/null; then
  exit 91
fi
if [ "$1" = -c ] && [ "$3" = ls-remote ] && [ "$4" = --refs ]; then
  readmode=$(cat %s)
  if [ "$readmode" = reject ]; then action=reject; else action=approve; fi
  printf 'url=%%s\n\n' "$6" | %s credential fill | %s credential "$action" || exit 99
  if [ "$readmode" = reject ]; then
    cat %s >&2
    printf "fatal: Authentication failed for '%%s'\n" "$6" >&2
    exit 128
  fi
  printf '%%s\trefs/heads/main\n' %s
  exit 0
fi
`, shellQuoteForHybridTest(sentinel), shellQuoteForHybridTest(mode), shellQuoteForHybridTest(git), shellQuoteForHybridTest(git), shellQuoteForHybridTest(sentinel), oid))
			ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
			for _, phase := range []string{"baseline", "postcheck"} {
				baselineWrite(t, log, nil, 0600)
				if phase == "baseline" {
					snapshot, err := newEffectSnapshot(ctx, source, effectOptions(ctx))
					if snapshot != nil {
						snapshot.close()
					}
					checkHybridOutcome(t, tc.mode, err)
				} else {
					baselineWrite(t, mode, []byte("accept"), 0600)
					snapshot, err := newEffectSnapshot(ctx, source, effectOptions(ctx))
					if err != nil {
						t.Fatal(err)
					}
					defer snapshot.close()
					baselineWrite(t, log, nil, 0600)
					baselineWrite(t, mode, []byte(tc.mode), 0600)
					_, err = snapshot.postcheck(ctx, source, effectOptions(ctx))
					checkHybridOutcome(t, tc.mode, err)
				}
				data, err := os.ReadFile(log)
				if err != nil || string(data) != tc.want {
					t.Errorf("%s helper actions = %q, want %q (read error: %v)", phase, data, tc.want, err)
				}
			}
		})
	}
}

func checkHybridOutcome(t *testing.T, mode string, err error) {
	t.Helper()
	if (err != nil) != (mode == "reject") {
		t.Fatalf("unexpected advertisement status: %v", err)
	}
	var facts *GitObservationError
	if errors.As(err, &facts) && strings.Contains(facts.Stderr, hybridTestSecret) {
		t.Error("helper stderr disclosed credential")
	}
}

func shellQuoteForHybridTest(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func installHybridGitTestWrapper(t *testing.T, git, branch string) {
	t.Helper()
	dir := t.TempDir()
	baselineWrite(t, filepath.Join(dir, "git"), []byte("#!/bin/sh\n"+branch+"\nexec "+shellQuoteForHybridTest(git)+" \"$@\"\n"), 0700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestEffectNamedBaselineRefusalWithoutNetwork(t *testing.T) {
	isolateHybridGit(t)
	_, ws := resultFixture(t)
	baselineGit(t, ws.RootDir, "remote", "add", "private", "https://example.invalid/private.git")
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	installHybridGitTestWrapper(t, git, `
if [ "$1" = -c ] && [ "$3" = ls-remote ] && [ "$4" = --refs ]; then
 printf '%s\n' "fatal: could not read Username for 'https://example.invalid': terminal prompts disabled" >&2
 exit 128
fi
`)
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		t.Fatal("engine launched")
		return gate.StageOutput{}, nil
	}}
	_, err = executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var unavailable *ExternalEffectCheckError
	if !errors.As(err, &unavailable) {
		t.Fatalf("expected baseline refusal with no engine launch: %v", err)
	}
	if unavailable.Evidence.Reason != "remote_baseline_authentication_failed" {
		t.Errorf("reason=%s, engine calls=%d", unavailable.Evidence.Reason, engine.calls)
	}
	if !strings.Contains(err.Error(), hybridTestGuidance) || !strings.Contains(err.Error(), `remote "private" (fetch URL #1)`) {
		t.Error("operator guidance or destination missing")
	}
}
