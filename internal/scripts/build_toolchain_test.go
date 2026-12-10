package scripts

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const supportURL = "https://go.dev/dl/?mode=json"
const supportResponse = `[{"version":"go1.27.3","stable":true},{"version":"go1.26.10","stable":true}]`

type toolchainFixture struct {
	root string
	env  []string
}

func toolchainWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	// Fixture paths select their temporary parent explicitly; bind the leaf
	// write to that parent rather than passing a tainted absolute path onward.
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := root.WriteFile(filepath.Base(path), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
}

func newToolchainFixture(t *testing.T) *toolchainFixture {
	t.Helper()
	f := &toolchainFixture{root: t.TempDir()}
	for _, name := range []string{"check-build-toolchain", "go-toolchain-pin.sh"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		toolchainWrite(t, filepath.Join(f.root, "internal/scripts", name), string(data))
	}
	toolchainWrite(t, filepath.Join(f.root, "go.work"), "go 1.27.0\ntoolchain go1.27.3\nuse .\n")
	toolchainWrite(t, filepath.Join(f.root, "go.mod"), "module fixture\ngo 1.27.0\ntoolchain go1.27.3\n")
	toolchainWrite(t, filepath.Join(f.root, "response.json"), supportResponse)
	tools := map[string]string{
		"git": `#!/bin/sh
case "${FAKE_GIT:-ok}" in
 fail) echo 'fixture git failure' >&2; exit 128 ;;
 warn) echo 'fixture git warning' >&2; echo "$FIXTURE_ROOT" ;;
 missing) echo "$FIXTURE_ROOT/missing"; exit 0 ;;
 *) echo "$FIXTURE_ROOT" ;;
esac
`,
		"go": `#!/bin/sh
case "$*" in
 'env GOWORK') echo "${FAKE_WORKSPACE:-$FIXTURE_ROOT/go.work}" ;;
 'env GOVERSION') echo "${FAKE_BUILD:-go1.27.3}" ;;
 'work edit -print '*) cat "$4" ;;
 'mod edit -print '*) cat "$4" ;;
 build*) echo compile >> "$FIXTURE_ROOT/compiled" ;;
 *) echo "unexpected fake go: $*" >&2; exit 91 ;;
esac
`,
		"date": "#!/bin/sh\necho 1700000000\n",
		"curl": `#!/bin/sh
[ "$1" != --version ] || { echo "curl ${FAKE_CURL_VERSION:-8.7.1} fixture"; exit 0; }
printf '%s\n' "$*" >> "$FIXTURE_ROOT/curl.calls"
if [ "${FAKE_CURL_RC:-0}" != 0 ]; then echo 'offline fixture diagnostic' >&2; exit "$FAKE_CURL_RC"; fi
out=''
while [ "$#" -gt 0 ]; do
 if [ "$1" = '--output' ]; then shift; out=$1; fi
 shift
done
[ -n "$out" ] || { echo 'missing curl output option' >&2; exit 92; }
cat "$FIXTURE_ROOT/response.json" > "$out"
printf '%s' "${FAKE_HTTP:-200}"
`,
	}
	for name, body := range tools {
		toolchainWrite(t, filepath.Join(f.root, "bin", name), body)
	}
	f.env = []string{
		"PATH=" + filepath.Join(f.root, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + filepath.Join(f.root, "home"), "XDG_CACHE_HOME=" + filepath.Join(f.root, "cache"),
		"GOMODCACHE=" + filepath.Join(f.root, "gomod"), "GOCACHE=" + filepath.Join(f.root, "gocache"),
		"FIXTURE_ROOT=" + f.root, "GOENV=off", "GOTOOLCHAIN=auto",
	}
	return f
}

func (f *toolchainFixture) run(t *testing.T, extra []string, args ...string) (int, string) {
	t.Helper()
	return f.command(t, extra, "bash", append([]string{filepath.Join(f.root, "internal/scripts/check-build-toolchain")}, args...)...)
}

func (f *toolchainFixture) command(t *testing.T, extra []string, program string, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = f.root, append(append([]string{}, f.env...), extra...)
	out, err := cmd.CombinedOutput()
	rc := 0
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			rc = exit.ExitCode()
		} else {
			t.Fatal(err)
		}
	}
	t.Logf("%s %v: rc=%d\n%s", program, args, rc, out)
	return rc, string(out)
}

func toolchainWant(t *testing.T, rc int, out string, want int, messages ...string) {
	t.Helper()
	if rc != want {
		t.Errorf("rc=%d, want %d: %s", rc, want, out)
	}
	for _, message := range messages {
		if !strings.Contains(out, message) {
			t.Errorf("missing %q: %s", message, out)
		}
	}
}

func (f *toolchainFixture) pin(t *testing.T, version string) {
	t.Helper()
	toolchainWrite(t, filepath.Join(f.root, "go.work"), "go 1.27.0\ntoolchain "+version+"\nuse .\n")
}

func (f *toolchainFixture) cache(t *testing.T, age int64, response string) {
	t.Helper()
	envelope := map[string]any{"version": 1, "source": supportURL, "fetched_at": 1700000000 - age, "releases": json.RawMessage(response)}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	toolchainWrite(t, filepath.Join(f.root, "cache/weft/go-support-window/v1.json"), string(data))
}

func TestBuildToolchainSupport(t *testing.T) {
	for _, tc := range []struct {
		name, pin, build, message string
		supportOnly               bool
		rc                        int
	}{
		{"supported", "go1.27.3", "go1.27.3", "OK", false, 0},
		{"unsupported_pin_equal", "go1.25.4", "go1.25.4", "unsupported pin", false, 1},
		{"unsupported_pin_only", "go1.25.4", "go1.27.3", "unsupported pin", true, 1},
		{"unsupported_actual", "go1.27.3", "go1.25.4", "unsupported build Go", true, 2},
		{"unsupported_actual_full", "go1.27.3", "go1.25.4", "unsupported build Go", false, 2},
		{"supported_mismatch", "go1.26.10", "go1.27.3", "does not match", false, 2},
		{"support_only", "go1.26.10", "go1.27.3", "OK", true, 0},
		{"prerelease", "go1.27rc1", "go1.27rc1", "stable", true, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newToolchainFixture(t)
			f.pin(t, tc.pin)
			var args []string
			if tc.supportOnly {
				args = []string{"--support-only"}
			}
			rc, out := f.run(t, []string{"FAKE_BUILD=" + tc.build}, args...)
			toolchainWant(t, rc, out, tc.rc, tc.message, "evidence=", "age=", "CONTRIBUTING.md")
			if strings.HasPrefix(tc.message, "unsupported ") {
				toolchainWant(t, rc, out, tc.rc, "  fix: select Go 1.27 or 1.26; follow CONTRIBUTING.md's \"Local toolchain and linter recipe\".")
				if strings.Contains(out, "restore the resolver/tooling or reconnect") {
					t.Error("unsupported compiler received an evaluation-failure remedy")
				}
			}
		})
	}
}

func TestBuildToolchainStartup(t *testing.T) {
	for _, failure := range []string{"git", "cd", "helper", "source", "source_exit", "source_unbound"} {
		t.Run(failure, func(t *testing.T) {
			f := newToolchainFixture(t)
			var env []string
			switch failure {
			case "git":
				env = []string{"FAKE_GIT=fail"}
			case "cd":
				env = []string{"FAKE_GIT=missing"}
			case "helper":
				if err := os.Remove(filepath.Join(f.root, "internal/scripts/go-toolchain-pin.sh")); err != nil {
					t.Fatal(err)
				}
			case "source":
				toolchainWrite(t, filepath.Join(f.root, "internal/scripts/go-toolchain-pin.sh"), "return 7\n")
			case "source_exit":
				toolchainWrite(t, filepath.Join(f.root, "internal/scripts/go-toolchain-pin.sh"), "exit 1\n")
			case "source_unbound":
				toolchainWrite(t, filepath.Join(f.root, "internal/scripts/go-toolchain-pin.sh"), "echo \"$missing_fixture_variable\"\n")
			}
			rc, out := f.run(t, env)
			toolchainWant(t, rc, out, 2, "REFUSE", "fix:", "evidence=unavailable", "age=unavailable")
		})
	}
}

func TestBuildToolchainGitWarning(t *testing.T) {
	f := newToolchainFixture(t)
	rc, out := f.run(t, []string{"FAKE_GIT=warn"})
	toolchainWant(t, rc, out, 0, "fixture git warning", "OK")
}

func TestBuildToolchainEvidence(t *testing.T) {
	for _, age := range []int64{0, 604799, 604800, 604801, -1} {
		t.Run(fmt.Sprint(age), func(t *testing.T) {
			f := newToolchainFixture(t)
			f.cache(t, age, supportResponse)
			rc, out := f.run(t, []string{"FAKE_CURL_RC=7"})
			want := 0
			if age < 0 || age >= 604800 {
				want = 2
			}
			toolchainWant(t, rc, out, want, "evidence=", "age=")
			if want == 2 {
				toolchainWant(t, rc, out, 2, "curl exit 7", "offline fixture diagnostic", "fix:")
			} else if _, err := os.Stat(filepath.Join(f.root, "curl.calls")); !os.IsNotExist(err) {
				t.Fatal("fresh cache unexpectedly contacted transport")
			}
		})
	}
	t.Run("refresh", func(t *testing.T) {
		f := newToolchainFixture(t)
		f.cache(t, 10, supportResponse)
		rc, out := f.run(t, []string{"FAKE_CURL_RC=28"}, "--refresh-support-window")
		toolchainWant(t, rc, out, 2, "curl exit 28", "offline fixture diagnostic")
	})
	t.Run("window_moves", func(t *testing.T) {
		f := newToolchainFixture(t)
		f.cache(t, 10, supportResponse)
		toolchainWrite(t, filepath.Join(f.root, "response.json"), `[{"version":"go1.29.0","stable":true},{"version":"go1.28.5","stable":true}]`)
		rc, out := f.run(t, nil)
		toolchainWant(t, rc, out, 0, "evidence=cache")
		rc, out = f.run(t, nil, "--refresh-support-window")
		toolchainWant(t, rc, out, 1, "unsupported pin", "  fix: select Go 1.29 or 1.28; follow CONTRIBUTING.md's \"Local toolchain and linter recipe\".")
	})
}

func TestBuildToolchainMalformedEvidence(t *testing.T) {
	for _, body := range []string{"[]", "{}", "invalid", `[{"version":"go1.27.3","stable":true}]`, `[{"version":"go1.27rc1","stable":true},{"version":"go1.26.1","stable":true}]`, `[{"version":"go1.27.3","stable":true},{"version":"go1.25.4","stable":true}]`} {
		t.Run(body, func(t *testing.T) {
			f := newToolchainFixture(t)
			toolchainWrite(t, filepath.Join(f.root, "response.json"), body)
			rc, out := f.run(t, nil)
			toolchainWant(t, rc, out, 2, "REFUSE", "evidence=", "age=")
			if _, err := os.Stat(filepath.Join(f.root, "cache/weft/go-support-window/v1.json")); !os.IsNotExist(err) {
				t.Fatal("invalid response published")
			}
		})
	}
}

func TestBuildToolchainTransport(t *testing.T) {
	f := newToolchainFixture(t)
	rc, out := f.run(t, nil)
	toolchainWant(t, rc, out, 0, "evidence=live", "age=0")
	data, err := os.ReadFile(filepath.Join(f.root, "curl.calls"))
	if err != nil {
		t.Fatal(err)
	}
	for _, option := range []string{"--connect-timeout 2", "--max-time 5", "--max-filesize 1048576", "--retry 0", "--proto =https", supportURL} {
		if !strings.Contains(string(data), option) {
			t.Errorf("transport missing %s: %s", option, data)
		}
	}
	for _, option := range []string{"--location", "--insecure"} {
		if strings.Contains(string(data), option) {
			t.Errorf("unsafe transport %s", option)
		}
	}
}

func TestBuildToolchainCacheSafety(t *testing.T) {
	for _, variant := range []string{"multiple", "corrupt", "wrong_source", "symlink", "write_failure"} {
		t.Run(variant, func(t *testing.T) {
			f := newToolchainFixture(t)
			f.cache(t, 10, supportResponse)
			path := filepath.Join(f.root, "cache/weft/go-support-window/v1.json")
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch variant {
			case "multiple":
				toolchainWrite(t, path, string(body)+"\n"+string(body))
			case "corrupt":
				toolchainWrite(t, path, "{")
			case "wrong_source":
				toolchainWrite(t, path, strings.ReplaceAll(string(body), supportURL, "https://example.invalid"))
			case "symlink":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(f.root, "response.json"), path); err != nil {
					t.Fatal(err)
				}
			case "write_failure":
				if err := os.RemoveAll(filepath.Join(f.root, "cache")); err != nil {
					t.Fatal(err)
				}
				toolchainWrite(t, filepath.Join(f.root, "cache"), "not a directory")
			}
			rc, out := f.run(t, []string{"FAKE_CURL_RC=7"})
			toolchainWant(t, rc, out, 2, "REFUSE", "age=", "fix:")
		})
	}
}

func TestBuildToolchainAdditionalBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, response, environment, message string
		rc                                   int
	}{
		{"redirect", supportResponse, "FAKE_HTTP=302", "HTTP 302", 2},
		{"old_curl", supportResponse, "FAKE_CURL_VERSION=8.3.0", "curl >= 8.4", 2},
		{"oversized", strings.Repeat(" ", 1048576) + supportResponse, "", "1 MiB", 2},
		{"multiple_json", supportResponse + "\n" + supportResponse, "", "invalid", 2},
		{"unsorted", `[{"version":"go1.28rc1","stable":false},{"version":"go1.26.10","stable":true},{"version":"go1.27.2","stable":true},{"version":"go1.27.3","stable":true}]`, "", "OK", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newToolchainFixture(t)
			toolchainWrite(t, filepath.Join(f.root, "response.json"), tc.response)
			var env []string
			if tc.environment != "" {
				env = []string{tc.environment}
			}
			rc, out := f.run(t, env)
			toolchainWant(t, rc, out, tc.rc, tc.message)
		})
	}
	t.Run("module_fallback", func(t *testing.T) {
		f := newToolchainFixture(t)
		rc, out := f.run(t, []string{"FAKE_WORKSPACE=off"})
		toolchainWant(t, rc, out, 0, "go.mod")
	})
	t.Run("missing_pin", func(t *testing.T) {
		f := newToolchainFixture(t)
		toolchainWrite(t, filepath.Join(f.root, "go.work"), "go 1.27.0\nuse .\n")
		rc, out := f.run(t, nil)
		toolchainWant(t, rc, out, 2, "toolchain directive")
	})
}
