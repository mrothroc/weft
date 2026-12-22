//go:build unix

package main

import (
	"debug/buildinfo"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/plugins/weft-local/gates/verification"
)

func TestVerificationGateSelectsPinnedGo(t *testing.T) {
	verifyGate(t, "available", "")
}

func TestVerificationGateMissingPinnedGo(t *testing.T) {
	for _, tc := range []struct{ mode, cause string }{
		{"offline", "GOPROXY=off"},
		{"missing", "missing_executable"},
		{"nonexec", "not_executable"},
		{"relative", "invalid_goroot"},
		{"refused", "toolchain_lookup_failed"},
	} {
		t.Run(tc.mode, func(t *testing.T) { verifyGate(t, tc.mode, tc.cause) })
	}
}

func TestVerificationGateUnreadablePin(t *testing.T) {
	verifyGate(t, "unreadable", "cannot read toolchain directive")
}

func writeFixture(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func fixtureData(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The fake substitutes only the outer go run compilation. Its child runs main,
// the real guard and Makefile, and cliartifact against an isolated Git project.
func verifyGate(t *testing.T, mode, cause string) {
	t.Helper()
	source := repoRoot(t)
	isolateGo(t)
	root, bin := t.TempDir(), t.TempDir()
	t.Chdir(root)
	out, err := exec.Command("go", "env", "GOROOT", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	goRoot, installed, ok := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if !ok {
		t.Fatalf("go env: %q", out)
	}
	pin, ambient := installed, bumpPatch(t, installed)
	major, minor := pinSeries(t, installed)
	if mode == "offline" {
		pin, ambient = fmt.Sprintf("go%d.%d.1", major, minor-1), installed
	}
	seedSupportWindowCache(t, installed)
	floor := fmt.Sprintf("go %d.%d.0\n", major, minor-2)
	writeFixture(t, "go.mod", "module example.invalid/fixture\n"+floor, 0600)
	writeFixture(t, "go.work", floor+"toolchain "+pin+"\nuse .\n", 0600)
	for _, path := range []string{".weft/process.yaml", "Makefile", "internal/scripts/go-toolchain-pin.sh", "internal/scripts/development-go-build"} {
		writeFixture(t, path, fixtureData(t, filepath.Join(source, path)), 0600)
	}
	const guard = "internal/scripts/check-build-toolchain"
	writeFixture(t, guard, "#!/usr/bin/env bash\necho guard \"$@\" >> events\n"+fixtureData(t, filepath.Join(source, guard)), 0700)
	for _, name := range []string{"weft", "weft-local"} {
		writeFixture(t, filepath.Join("cmd", name, "main.go"), "package main\nfunc main() {}\n", 0600)
	}
	writeFixture(t, "changed/probe_test.go", fmt.Sprintf(probeSource, pin, filepath.Join(goRoot, "bin", "go")), 0600)
	gitfixture.Init(t, root, gitfixture.InitOptions{})
	gitfixture.Run(t, root, "add", ".")
	gitfixture.Run(t, root, "commit", "-qm", "base")
	base := gitfixture.Run(t, root, "rev-parse", "HEAD")
	writeFixture(t, "changed/change.go", "package changed\n", 0600)
	gitfixture.Run(t, root, "add", "changed/change.go")
	gitfixture.Run(t, root, "commit", "-qm", "candidate")
	head := gitfixture.Run(t, root, "rev-parse", "HEAD")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	makePath, err := exec.LookPath("make")
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(bin, "make"), "#!/bin/sh\necho make >> events\nexec \""+makePath+"\" \"$@\"\n", 0700)
	if mode == "nonexec" {
		writeFixture(t, "bad root/bin/go", "unusable", 0600)
	}
	for key, value := range map[string]string{
		"driver": filepath.Join(goRoot, "bin", "go"), "mode": mode,
		"wrapper": self, "pin": pin, "ambient": ambient,
	} {
		writeFixture(t, filepath.Join(bin, key), value, 0600)
	}
	writeFixture(t, filepath.Join(bin, "go"), gateGo, 0700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("FIXTURE_SENTINEL", "parent")
	got, err := (&verification.BuildTestGate{}).Evaluate(t.Context(), verification.VerificationInput{
		Root: root, BaseCommit: base, ResultRef: &executor.WorkspaceResultRef{BaseCommit: base, HeadCommit: head},
	})
	if err != nil {
		t.Fatal(err)
	}
	events := fixtureData(t, "events")
	t.Logf("gate events:\n%sfindings: %+v", events, got.Findings)
	if !strings.HasPrefix(events, "build\nwrapper\n") {
		t.Fatal("configured gate command did not run after build")
	}
	if cause != "" {
		reason, wantEvents := "pinned_toolchain_unavailable pin="+pin, "lookup\n"
		if mode == "unreadable" {
			reason, wantEvents = "toolchain_pin_unresolved", ""
		}
		if got.CheckSucceeded || len(got.Findings) == 0 || got.Findings[0].Severity != "CRITICAL" {
			t.Fatal("want blocking gate refusal")
		}
		msg := got.Findings[0].Message
		if mode == "offline" && (!strings.Contains(msg, "cause=toolchain_lookup_failed") || !strings.Contains(msg, "go:")) {
			t.Error("missing offline lookup cause or Go diagnostic")
		}
		if !strings.Contains(msg, reason) || !strings.Contains(msg, cause) || strings.Contains(msg, "secret") {
			t.Errorf("missing safe typed reason %q and cause %q", reason, cause)
		}
		if events != "build\nwrapper\n"+wantEvents+"exit 1\n" {
			t.Error("want wrapper exit 1 before exact check, staging and tests")
		}
		return
	}
	if !got.CheckSucceeded || len(got.Findings) != 0 || events != "build\nwrapper\nlookup\nguard\nmake\nguard --support-only\ntest\nexit 0\n" {
		t.Fatalf("want successful gate under %s with one lookup and one staging pass", pin)
	}
	for _, path := range []string{"weft", "weft-local", "internal/plugin/bundled/staged/weft-local/bin/weft-local"} {
		info, err := buildinfo.ReadFile(path)
		if err != nil || info.GoVersion != pin {
			t.Fatalf("want %s built with %s, got %v, %v", path, pin, info, err)
		}
	}
}

const gateGo = `#!/bin/sh
set -eu
bin=$(dirname "$0")
real=$(cat "$bin/driver")
mode=$(cat "$bin/mode")
case "$*" in
  'build ./...')
    test "$FIXTURE_SENTINEL" = parent
    "$real" "$@"
    echo build >> events ;;
  'run -tags=weft_repo_lint ./tools/verification-go-test -- test -timeout=14m0s -count=1 -v ./changed')
    test "$TZ" = UTC && test -z "${FIXTURE_SENTINEL-}${GOPROXY-}${GOTOOLCHAIN-}" || exit 2
    echo wrapper >> events
    shift 3
    rc=0
    GOPROXY=off GOENV=off VERIFICATION_WRAPPER_FIXTURE=1 "$(cat "$bin/wrapper")" "$@" || rc=$?
    echo exit "$rc" >> events
    exit "$rc" ;;
  'env GOWORK') exec "$real" "$@" ;;
  'work edit -print '*)
    if test "$mode" = unreadable; then echo 'read failed' >&2; exit 1; fi
    exec "$real" "$@" ;;
  'env GOVERSION') cat "$bin/ambient" ;;
  'env GOROOT')
    echo lookup >> events
    test "$GOTOOLCHAIN" = "$(cat "$bin/pin")"
    case "$mode" in
      offline) PATH="$bin" exec "$real" "$@" ;;
      missing|nonexec) echo "$PWD/bad root" ;;
      relative) echo relative ;;
      refused) echo 'download https://user:secret@invalid.example refused' >&2; exit 1 ;;
      *) dirname "$(dirname "$real")" ;;
    esac ;;
  *) echo "unexpected ambient go $*" >&2; exit 2 ;;
esac
`

const probeSource = `package changed
import ("os"; "os/exec"; "runtime"; "strings"; "testing")
func TestCompiler(t *testing.T) {
	if runtime.Version() != %q || os.Getenv("GOTOOLCHAIN") != "auto" || os.Getenv("GO_WEFT_CLI_REAL_GO") != %q {
		t.Fatal("wrong test compiler or handoff", runtime.Version(), os.Getenv("GOTOOLCHAIN"), os.Getenv("GO_WEFT_CLI_REAL_GO"))
	}
	out, err := exec.Command(os.Getenv("GO_WEFT_CLI_GO_SHIM"), "env", "GOVERSION").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != runtime.Version() { t.Fatal("nested shim", err, string(out)) }
	f, err := os.OpenFile("../events", os.O_APPEND|os.O_WRONLY, 0)
	if err != nil { t.Fatal(err) }
	defer f.Close()
	if _, err := f.WriteString("test\n"); err != nil { t.Fatal(err) }
}
`

func TestToolchainSelectionErrors(t *testing.T) {
	source := repoRoot(t)
	for _, tc := range []struct{ name, lookup, reason, cause string }{
		{"no directive", "exit 2", "toolchain_pin_unresolved", "resolve_directive"},
		{"download", "echo https://user:secret@invalid.example >&2; exit 1", "pinned_toolchain_unavailable", "toolchain_lookup_failed"},
		{"empty", "echo", "pinned_toolchain_unavailable", "invalid_goroot"},
		{"path list", "echo /a:/b", "pinned_toolchain_unavailable", "invalid_goroot"},
		{"multiline", "echo /a; echo /b", "pinned_toolchain_unavailable", "invalid_goroot"},
		{"missing", "echo \"$PWD\"", "pinned_toolchain_unavailable", "missing_executable"},
		{"nonexec", "echo \"$PWD\"", "pinned_toolchain_unavailable", "not_executable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateGo(t)
			t.Chdir(t.TempDir())
			const resolver = "internal/scripts/go-toolchain-pin.sh"
			writeFixture(t, resolver, fixtureData(t, filepath.Join(source, resolver)), 0600)
			pin := runtime.Version()
			metadata := "toolchain " + pin
			if tc.name == "no directive" {
				metadata = ""
				pin = "unknown"
			}
			if tc.name == "nonexec" {
				writeFixture(t, "bin/go", "fixture", 0600)
			}
			dir := t.TempDir()
			writeFixture(t, filepath.Join(dir, "go"), fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "env GOWORK") echo off ;;
  "mod edit") echo "%s" ;;
  "env GOROOT") %s ;;
  *) exit 2 ;;
esac
`, metadata, tc.lookup), 0700)
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			defer restoreBuildEnvironment()()
			err := selectPinnedGo()
			var reason *toolchainError
			if !errors.As(err, &reason) || reason.Pin != pin || reason.Reason != tc.reason || reason.Cause != tc.cause || errors.Unwrap(reason) == nil {
				t.Fatalf("wrong refusal: %v", err)
			}
			msg := err.Error()
			if strings.Contains(msg, "secret") || strings.Contains(msg, "invalid.example") || len(msg) > 640 {
				t.Fatalf("unsafe diagnostic: %q", msg)
			}
		})
	}
}

func TestVerificationChildToolchainAuto(t *testing.T) {
	root := repoRoot(t)
	isolateGo(t)
	t.Chdir(t.TempDir())
	const resolver = "internal/scripts/go-toolchain-pin.sh"
	writeFixture(t, resolver, fixtureData(t, filepath.Join(root, resolver)), 0600)
	pin := runtime.Version()
	major, minor := pinSeries(t, pin)
	writeFixture(t, "go.mod", fmt.Sprintf("module example.invalid/parent\ngo %d.%d.0\ntoolchain %s\n", major, minor-1, pin), 0600)
	higher := bumpPatch(t, pin)
	bin := t.TempDir()
	writeFixture(t, filepath.Join(bin, higher), "#!/bin/sh\necho selected > selected\nexit 42\n", 0700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	defer restoreBuildEnvironment()()
	if err := selectPinnedGo(); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "off")
	writeFixture(t, "go.mod", "module example.invalid/child\ngo "+strings.TrimPrefix(higher, "go")+"\n", 0600)
	out, err := exec.Command("go", "env", "GOVERSION").CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 42 || fixtureData(t, "selected") != "selected\n" {
		t.Fatalf("child did not select %s: %v %s", higher, err, out)
	}
}

func TestVerificationRestoresEnvironment(t *testing.T) {
	for _, stop := range []string{"preflight", "stage", "test"} {
		t.Run(stop, func(t *testing.T) {
			isolateGo(t)
			t.Setenv("GOROOT", "original")
			t.Setenv("GOTOOLCHAIN", "path")
			if stop == "stage" {
				if err := os.Unsetenv("GOTOOLCHAIN"); err != nil {
					t.Fatal(err)
				}
			}
			original, wasSet := os.LookupEnv("GOTOOLCHAIN")
			path := os.Getenv("PATH")
			status := run("verification-go-test", []string{"test"}, io.Discard, nil, func(io.Writer) error {
				if err := os.Setenv("PATH", "changed"); err != nil {
					t.Fatal(err)
				}
				if err := os.Setenv("GOTOOLCHAIN", "auto"); err != nil {
					t.Fatal(err)
				}
				if err := os.Unsetenv("GOROOT"); err != nil {
					t.Fatal(err)
				}
				if stop == "preflight" {
					return errors.New(stop)
				}
				return nil
			}, func() error {
				if stop == "stage" {
					return errors.New(stop)
				}
				return nil
			}, func([]string) int { return 0 })
			current, isSet := os.LookupEnv("GOTOOLCHAIN")
			if (status == 0) != (stop == "test") || os.Getenv("PATH") != path || os.Getenv("GOROOT") != "original" || current != original || isSet != wasSet {
				t.Fatalf("environment or status after %s (exit %d)", stop, status)
			}
		})
	}
}
