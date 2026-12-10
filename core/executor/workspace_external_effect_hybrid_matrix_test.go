package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/gitcompat"
)

const (
	hybridMatrixDeadline     = 8 * time.Second
	hybridMatrixReadDeadline = 12 * time.Second
	hybridMatrixTimeoutExit  = 124
)

// Only the fixture transport owns its process group. The observer's normal
// cancellation contract leaves descendants alone.
func init() {
	if len(os.Args) >= 4 && os.Args[1] == "--fixture-advertisement" {
		os.Exit(runMatrixAdvertisement())
	}
}

func runMatrixAdvertisement() int {
	ctx, cancel := context.WithTimeout(context.Background(), hybridMatrixDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[2], os.Args[3:]...) // #nosec G702 -- matrix re-exec helper; argv is the parent test's selected fixture Git and its forwarded arguments.
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = time.Second
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return hybridMatrixTimeoutExit
	case errors.As(err, &exit):
		return exit.ExitCode()
	case err != nil:
		return 125
	default:
		return 0
	}
}

func TestEffectCredentialHybridProtocolMatrix(t *testing.T) {
	runHybridMatrix(t, false)
}

func TestEffectCredentialHybridHTTPSMatrix(t *testing.T) {
	runHybridMatrix(t, true)
}

func runHybridMatrix(t *testing.T, https bool) {
	t.Helper()
	hostGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	hostGit, err = filepath.Abs(hostGit)
	if err != nil {
		t.Fatal(err)
	}
	versions := []struct{ version, key string }{
		{"2.36.0", "WEFT_TEST_EXTERNAL_EFFECT_GIT_2_36_0"},
		{"2.39.5", "WEFT_TEST_EXTERNAL_EFFECT_GIT_2_39_5"},
		{"2.50.1", "WEFT_TEST_EXTERNAL_EFFECT_GIT_2_50_1"},
	}
	pins := make(map[string]string, len(versions))
	for _, pin := range versions {
		pins[pin.key] = os.Getenv(pin.key)
	}
	developerDir := os.Getenv("DEVELOPER_DIR")
	isolateMatrixGit(t)
	if developerDir != "" {
		t.Setenv("DEVELOPER_DIR", developerDir)
	}
	rawVersion := runMatrixTool(t, hostGit, "--version")
	version, valid := gitcompat.ParseVersion(rawVersion)
	if !valid {
		t.Fatalf("cannot identify host Git version: %q", rawVersion)
	}
	// Resolve the developer-tool launcher once so nested helper lookups use
	// the same Git installation as the version probe.
	if hostGit == "/usr/bin/git" && strings.Contains(rawVersion, "Apple Git-") {
		resolved := strings.TrimSpace(runMatrixTool(t, "/usr/bin/xcrun", "--no-cache", "--find", "git"))
		if !filepath.IsAbs(resolved) || resolved == hostGit || runMatrixTool(t, resolved, "--version") != rawVersion {
			t.Fatal("developer tool lookup did not resolve the host Git installation")
		}
		hostGit = resolved
	}
	t.Setenv("DEVELOPER_DIR", "")
	for _, pin := range versions {
		t.Run(pin.version, func(t *testing.T) {
			git := pins[pin.key]
			if git == "" {
				t.Skip("SKIP: pinned Git " + pin.version + " not provisioned")
			}
			if !filepath.IsAbs(git) || runMatrixTool(t, git, "--version") != "git version "+pin.version+"\n" {
				t.Fatal("matrix needs the exact pinned Git executable")
			}
			exerciseHybridMatrix(t, git, https, false)
		})
	}
	t.Run(fmt.Sprintf("host-git-%d.%d.%d", version[0], version[1], version[2]), func(t *testing.T) {
		exerciseHybridMatrix(t, hostGit, https, strings.Contains(rawVersion, " (Apple Git-"))
	})
}

// The test must also isolate Git calls that take their environment from the
// process directly. Setenv records the previous state for restoration.
func isolateMatrixGit(t *testing.T) {
	t.Helper()
	private := t.TempDir()
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	global, system := filepath.Join(private, "global"), filepath.Join(private, "system")
	baselineWrite(t, global, nil, 0600)
	baselineWrite(t, system, nil, 0600)
	for key, value := range map[string]string{
		"PATH": "/usr/bin:/bin", "HOME": private, "XDG_CONFIG_HOME": private, "TMPDIR": private, "LC_ALL": "C",
		"GIT_CONFIG_GLOBAL": global, "GIT_CONFIG_SYSTEM": system, "GIT_CONFIG_NOSYSTEM": "0",
		"GIT_TERMINAL_PROMPT": "0", "GIT_ASKPASS": "/usr/bin/false", "SSH_ASKPASS": "/usr/bin/false",
	} {
		t.Setenv(key, value)
	}
}

func runMatrixTool(t *testing.T, binary string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hybridMatrixDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("tool %v failed: %v (context: %v)", args, err, ctx.Err())
	}
	return string(out)
}

func assertMatrixHelpers(t *testing.T, ctx context.Context, git, reader string, allowed map[string]bool, apple bool) {
	t.Helper()
	snapshot := &effectSnapshot{git: git, reader: reader, remoteEnv: os.Environ()}
	view, err := snapshot.credentialView(ctx)
	if err != nil || !view.complete {
		t.Fatalf("cannot verify the fixture helper inventory: %v (context: %v)", err, ctx.Err())
	}
	var helpers []string
	onlyFixtures := true
	var appleHelper bool
	var resetAfterApple bool
	for _, entry := range view.entries {
		if entry.key == "credential.helper" && entry.scope == effectAppleSystemScope && entry.helper() {
			if appleHelper || entry.value != "osxkeychain" {
				t.Fatalf("unexpected bundled helper: %q", entry.value)
			}
			appleHelper = true
			continue
		}
		if appleHelper && !resetAfterApple && entry.scope != effectAppleSystemScope {
			resetAfterApple = entry.scope == "system" && entry.key == "credential.helper" && entry.hasValue && entry.value == ""
			if !resetAfterApple {
				t.Fatal("the fixture system reset must precede every fixture helper")
			}
		}
		if entry.helper() {
			helpers = append(helpers, entry.value)
			onlyFixtures = onlyFixtures && allowed[entry.value]
		}
	}
	if apple && !resetAfterApple {
		t.Fatal("expected the bundled helper followed by the fixture system reset")
	}
	if !onlyFixtures {
		t.Fatalf("unexpected helpers in fixture configuration: %q", helpers)
	}
}

func exerciseHybridMatrix(t *testing.T, git string, https, apple bool) {
	t.Helper()
	installHybridGitTestWrapper(t, git, "")
	source := baselineSource(t)
	remoteURL := "https://example.invalid/destination.git"
	caConfig := ""
	if https {
		remote := newPrivateEffectRemote(t, source)
		remoteURL = remote.url
		caConfig = fmt.Sprintf("[http]\nsslCAInfo = %q\n", remote.ca)
	}
	baselineGit(t, source, "remote", "add", "origin", remoteURL)
	dir := t.TempDir()
	named, absolute := filepath.Join(dir, "git-credential-fixture"), filepath.Join(dir, "helper")
	mode, log, config, system := filepath.Join(dir, "mode"), filepath.Join(dir, "actions"), filepath.Join(dir, "config"), filepath.Join(dir, "system")
	script := fmt.Sprintf(`#!/bin/sh
label=$1
shift
printf '%%s:%%s:%%s\n' "$label" "$2" "$1" >> %s
cat >> %s
if [ "$label" = N ] && [ "$2" = get ]; then
   printf 'username=fixture-user\npassword='
   if [ "$(cat %s)" = reject ]; then printf 'wrong-fixture-password\n'; else printf 'fixture-password\n'; fi
fi
`, shellQuoteForHybridTest(log), shellQuoteForHybridTest(log), shellQuoteForHybridTest(mode))
	baselineWrite(t, named, []byte(script), 0700)
	baselineWrite(t, absolute, []byte(script), 0700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	baselineWrite(t, config, nil, 0600)
	baselineWrite(t, system, []byte("[credential]\nhelper =\n"), 0600)
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_SYSTEM", system)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "0")
	if !https {
		oid := baselineGit(t, source, "rev-parse", "HEAD")
		installHybridGitTestWrapper(t, git, fmt.Sprintf(`
if [ "$1" = -c ] && [ "$3" = ls-remote ] && [ "$4" = --refs ]; then
  readmode=$(cat %s)
  if [ "$readmode" = reject ]; then action=reject; else action=approve; fi
  resolved=$(%s ls-remote --get-url -- "$6") || exit 99
  wire=$(printf 'url=%%s/\n\n' "${resolved%%/}" | %s credential fill) || exit 128
  printf '%%s\n\n' "$wire" | %s credential "$action" || exit 99
  if [ "$readmode" = reject ]; then
     printf "fatal: Authentication failed for '%%s'\n" "$6" >&2
     exit 128
  fi
  printf '%%s\trefs/heads/main\n' %s
  exit 0
fi
`, shellQuoteForHybridTest(mode), shellQuoteForHybridTest(git), shellQuoteForHybridTest(git), shellQuoteForHybridTest(git), oid))
	}
	transport, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installHybridGitTestWrapper(t, transport, `
if [ "$1" = -c ] && [ "$3" = ls-remote ] && [ "$4" = --refs ]; then
  exec `+shellQuoteForHybridTest(testBinary)+` --fixture-advertisement `+shellQuoteForHybridTest(transport)+` "$@"
fi
`)
	stockGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	general := func(value string) string { return fmt.Sprintf("[credential]\nhelper = %q\n", value) }
	scoped := func(url, value string) string { return fmt.Sprintf("[credential %q]\nhelper = %q\n", url, value) }
	n, a, i, tail := `fixture N "two words"`, absolute+` A "two words"`, "!"+absolute+` I "two words"`, `fixture T "two words"`
	launcher := `fixture N "$(case "$0" in *fixture-witness*) printf two;; *) printf bad;; esac)"`
	allowed := map[string]bool{n: true, a: true, i: true, tail: true, "fixture N ~/argument": true, launcher: true}
	reader := t.TempDir()
	t.Run("bundled-system-layer", func(t *testing.T) {
		if !apple {
			t.Skip("SKIP: bundled system layer requires Apple Git")
		}
		checkMatrixAppleInventory(t, stockGit, reader)
	})
	baselineWrite(t, filepath.Join(dir, "extra.gitconfig"), []byte(general(a)), 0600)
	aliasURL := "https://alias.invalid/destination.git"
	userURL := strings.Replace(remoteURL, "https://", "https://fixture-user@", 1)
	rewrite := fmt.Sprintf("[url %q]\n insteadOf = https://alias.invalid/\n", strings.TrimSuffix(userURL, "destination.git"))
	for _, tc := range []struct {
		name, lower, upper string
		stock              bool
		chain              string
	}{
		{"named-absolute", general(a), general(n) + general(tail), false, "ANT"},
		{"inline", general(i), general(n), true, "IN"},
		{"inline-after-get", "", general(n) + scoped(remoteURL, i), true, "NI"},
		{"reset", general(i), scoped(remoteURL, "") + scoped(remoteURL, n) + general(a), false, "NA"},
		{"unmatched", "", general(n) + scoped(remoteURL+"-other", i), false, "N"},
		{"path-before-removal", general(i), "[credential]\nuseHttpPath = false\n" + scoped(remoteURL, "") + scoped(remoteURL, n), false, "N"},
		{"tilde-argument", "", "[credential]\nhelper = fixture N ~/argument\n", false, "N"},
		{"empty-after-reset", general(i), scoped(remoteURL, ""), false, ""},
		{"proxy-context", "", "[http]\nproxy = \"\"\n" + general(n), true, "N"},
		{"scoped-redirect", "", fmt.Sprintf("[http %q]\nfollowRedirects = true\n", remoteURL) + general(n), true, "N"},
		{"reset-to-inline", general(a), scoped(remoteURL, "") + scoped(remoteURL, i) + scoped(remoteURL, n), true, "IN"},
		{"partial-before-username", "", "[include]\npath = extra.gitconfig\n" + scoped("fixture-user@", i) + "[credential]\nusername = fixture-user\n" + general(n), false, "AN"},
		{"partial-after-username", "", "[credential]\nusername = fixture-user\n" + scoped("fixture-user@", i) + general(n), true, "IN"},
		{"rewrite-and-user-scope", "", rewrite + general(n) + scoped(userURL, i), true, "NI"},
		{"launcher-state", "", general(launcher), true, "N"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !https {
				switch tc.name {
				case "path-before-removal", "partial-before-username":
					t.Skip("requires HTTPS: separate credential plumbing calls rebuild the initial context")
				}
			}
			operand := remoteURL
			if tc.name == "rewrite-and-user-scope" {
				operand = aliasURL
			}
			ctx, cancel := context.WithTimeout(t.Context(), hybridMatrixDeadline)
			defer cancel()
			if _, err := effectGit(ctx, stockGit, source, os.Environ(), "remote", "set-url", "origin", operand); err != nil {
				t.Fatalf("set fixture URL: %v", err)
			}
			baselineWrite(t, system, []byte(general("")+tc.lower), 0600)
			baselineWrite(t, config, []byte(caConfig+"[credential]\nuseHttpPath = true\n"+tc.upper), 0600)
			assertMatrixHelpers(t, ctx, stockGit, reader, allowed, apple)
			cancel()
			for _, phase := range []string{"baseline", "postcheck"} {
				// The postcheck baseline is the same for both credential choices:
				// build it once and reuse the read-only snapshot for each. Both
				// choices still run their own postcheck and keep separate logs.
				var before *effectSnapshot
				if phase == "postcheck" {
					if tc.chain == "" {
						// Supply a credential to obtain a baseline, then test the empty chain.
						baselineWrite(t, config, []byte(caConfig+"[credential]\nuseHttpPath = true\n"+tc.upper+general(n)), 0600)
						baselineWrite(t, mode, []byte("accept"), 0600)
						before = openHybridBaseline(t, source)
						baselineWrite(t, config, []byte(caConfig+"[credential]\nuseHttpPath = true\n"+tc.upper), 0600)
					} else {
						baselineWrite(t, mode, []byte("accept"), 0600)
						before = openHybridBaseline(t, source)
					}
					defer before.close()
				}
				for _, reject := range []bool{false, true} {
					choice := "accept"
					if reject {
						choice = "reject"
					}
					baselineWrite(t, mode, []byte(choice), 0600)
					stock, stockErr := hybridHTTPSRead(t, log, func() error {
						ctx, cancel := context.WithTimeout(t.Context(), hybridMatrixDeadline+time.Second)
						defer cancel()
						_, err := effectGit(ctx, stockGit, reader, os.Environ(), "-c", "http.followRedirects=false", "ls-remote", "--refs", "--", operand)
						checkMatrixDeadline(t, ctx, phase, choice, "stock", err)
						return err
					})
					got, gotErr := hybridHTTPSRead(t, log, func() error {
						ctx, cancel := context.WithTimeout(t.Context(), hybridMatrixReadDeadline)
						defer cancel()
						if before != nil {
							_, err := before.postcheck(ctx, source, effectOptions(ctx))
							checkMatrixDeadline(t, ctx, phase, choice, "protected", err)
							return err
						}
						snapshot, err := newEffectSnapshot(ctx, source, effectOptions(ctx))
						if snapshot != nil {
							snapshot.close()
						}
						checkMatrixDeadline(t, ctx, phase, choice, "protected", err)
						return err
					})
					if (stockErr != nil) != (reject || tc.chain == "") || (gotErr != nil) != (reject || tc.chain == "") {
						t.Fatalf("%s %s: stock status %v, protected status %v", phase, choice, stockErr, gotErr)
					}
					verb := "store"
					if reject {
						verb = "erase"
					}
					var chain strings.Builder
					expected := stock[:0:0]
					for _, call := range stock {
						if strings.Contains(call, ":"+verb+":") {
							chain.WriteByte(call[0])
						}
						if tc.stock || !strings.Contains(call, ":erase:") {
							expected = append(expected, call)
						}
					}
					if chain.String() != tc.chain {
						t.Fatalf("%s %s: stock helper chain=%q want=%q", phase, choice, chain.String(), tc.chain)
					}
					if strings.Join(got, "\n") != strings.Join(expected, "\n") {
						t.Errorf("%s %s: helper actions or wire differed, got %v want %v", phase, choice, hybridActionLabels(got), hybridActionLabels(expected))
					}
				}
			}
		})
	}
}

// This uses only configuration inventory, even while the bundled helper
// remains selected. It never runs credential plumbing or opens a transport.
func checkMatrixAppleInventory(t *testing.T, git, reader string) {
	t.Helper()
	dir := t.TempDir()
	system, global := filepath.Join(dir, "system"), filepath.Join(dir, "global")
	baselineWrite(t, system, []byte("[credential]\nhelper = sys-fixture\n"), 0600)
	baselineWrite(t, global, []byte("[credential]\nhelper = global-fixture\n"), 0600)
	t.Setenv("GIT_CONFIG_SYSTEM", system)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	snapshot := &effectSnapshot{git: git, reader: reader, remoteEnv: os.Environ()}
	ctx, cancel := context.WithTimeout(t.Context(), hybridMatrixDeadline)
	defer cancel()
	view, err := snapshot.credentialView(ctx)
	if err != nil || !view.complete || !view.hasAppleLayer() {
		t.Fatalf("cannot establish bundled configuration provenance: %v", err)
	}
	var chain []string
	var scopes []string
	for _, entry := range view.entries {
		if entry.helper() {
			chain = append(chain, entry.value)
			scopes = append(scopes, entry.scope)
			if !entry.shimEligible() {
				t.Fatalf("named helper unexpectedly ineligible: %q", entry.value)
			}
		}
	}
	if strings.Join(chain, ",") != "osxkeychain,sys-fixture,global-fixture" ||
		strings.Join(scopes, ",") != effectAppleSystemScope+",system,global" {
		t.Fatalf("bundled/system/global chain = %q in scopes %q", chain, scopes)
	}
	if view.alternateContext() {
		t.Fatal("bundled configuration unexpectedly changes the credential context")
	}
	profile := t.TempDir()
	root, err := os.OpenRoot(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := writeEffectCredentialConfig(root, view.entries); err != nil {
		t.Fatal(err)
	}
	if !snapshot.matchesCredentialProfile(ctx, effectProfileEnv(view, profile), view.entries, view.entries) {
		t.Fatal("bundled configuration did not round-trip through the reset and ordered replay")
	}
}

func checkMatrixDeadline(t *testing.T, ctx context.Context, phase, choice, path string, err error) {
	t.Helper()
	var command *GitObservationError
	timedOut := errors.As(err, &command) && command.ExitCode != nil && *command.ExitCode == hybridMatrixTimeoutExit
	if timedOut || ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%s %s %s Git or helper exceeded the invocation deadline", phase, choice, path)
	}
}

func openHybridBaseline(t *testing.T, source string) *effectSnapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), hybridMatrixReadDeadline)
	defer cancel()
	before, err := newEffectSnapshot(ctx, source, effectOptions(ctx))
	checkMatrixDeadline(t, ctx, "postcheck", "accept", "baseline setup", err)
	if err != nil {
		t.Fatal(err)
	}
	return before
}

func hybridHTTPSRead(t *testing.T, log string, read func() error) ([]string, error) {
	t.Helper()
	baselineWrite(t, log, nil, 0600)
	err := read()
	raw, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	var calls []string
	for _, line := range strings.SplitAfter(string(raw), "\n") {
		if len(line) > 2 && line[1] == ':' {
			calls = append(calls, line)
		} else if len(calls) > 0 {
			calls[len(calls)-1] += line
		}
	}
	var diagnostic *GitObservationError
	if errors.As(err, &diagnostic) && strings.Contains(diagnostic.Stderr, "fixture-password") {
		t.Error("helper secret escaped")
	}
	return calls, err
}

func hybridActionLabels(calls []string) []string {
	labels := make([]string, 0, len(calls))
	for _, call := range calls {
		labels = append(labels, strings.SplitN(call, ":", 3)[1])
	}
	return labels
}
