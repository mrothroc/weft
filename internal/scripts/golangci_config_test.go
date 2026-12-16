package scripts

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func configPinnedBinary(t *testing.T) (string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pinOut, err := exec.CommandContext(ctx, "make", "-C", "../..", "--no-print-directory", "-s", "print-golangci-lint-version").Output()
	if err != nil {
		t.Fatalf("cannot resolve linter pin: %v", err)
	}
	pin := strings.TrimSpace(string(pinOut))
	out, err := exec.CommandContext(ctx, "bash", "golangci-lint-bin", "resolve", pin).Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 3 {
			t.Skipf("pinned linter %s absent: offline config proof SKIPPED; run make install-golangci-lint", pin)
		}
		t.Fatalf("cannot resolve pinned linter: %v", err)
	}
	bin := strings.TrimSpace(string(out))
	version, err := exec.CommandContext(ctx, bin, "--version").CombinedOutput()
	if err != nil || !strings.Contains(string(version), "version "+strings.TrimPrefix(pin, "v")+" ") {
		t.Fatalf("wrong pinned binary: %v: %s", err, version)
	}
	return pin, bin
}

func configFixture(t *testing.T, bin string, invalid bool) *toolchainFixture {
	t.Helper()
	f := toolchainMakeFixture(t)
	for _, name := range []string{"golangci-lint-bin", "golangci-lint.sum", "golangci-config-verify", "go-work-modules", "file-length-config.sh"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		toolchainWrite(t, filepath.Join(f.root, "internal/scripts", name), string(data))
	}
	config, err := os.ReadFile("../../.golangci.yml")
	if err != nil {
		t.Fatal(err)
	}
	if invalid {
		config = append(config, []byte("\nbogus_key: true\n")...)
	}
	toolchainWrite(t, filepath.Join(f.root, ".golangci.yml"), string(config))
	// The consumers resolve only the verified pinned install, never PATH: point
	// the fixture's cache at the one that holds the real binary
	// (<cache>/weft/golangci-lint-<pin>-<key>/bin/golangci-lint).
	cache := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(bin))))
	f.env = append(f.env, "XDG_CACHE_HOME="+cache, "PATH="+filepath.Join(f.root, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"https_proxy", "HTTPS_PROXY", "http_proxy", "HTTP_PROXY", "all_proxy", "ALL_PROXY"} {
		f.env = append(f.env, name+"=http://127.0.0.1:9")
	}
	f.env = append(f.env, "no_proxy=", "NO_PROXY=", "GOPROXY=off")
	return f
}

func TestGolangciConfigOffline(t *testing.T) {
	_, bin := configPinnedBinary(t)
	for _, invalid := range []bool{false, true} {
		name := "real_config"
		if invalid {
			name = "unknown_key"
		}
		t.Run(name, func(t *testing.T) {
			f := configFixture(t, bin, invalid)
			rc, out := f.command(t, nil, "sh", filepath.Join(f.root, "internal/scripts/golangci-config-verify"), bin)
			if invalid {
				if rc == 0 {
					t.Fatalf("unknown config key silently accepted: %s", out)
				}
				if !strings.Contains(out, "bogus_key") || !strings.Contains(out, "additional properties") {
					t.Fatalf("wrong refusal: %s", out)
				}
			} else {
				toolchainWant(t, rc, out, 0)
			}
		})
	}
}

func TestGolangciConfigConsumers(t *testing.T) {
	pin, bin := configPinnedBinary(t)
	t.Run("make_lint", func(t *testing.T) {
		f := configFixture(t, bin, true)
		rc, out := f.command(t, nil, "make", "lint", "VERSION=0.0.0-dev")
		toolchainWant(t, rc, out, 2, "bogus_key", "ERROR: .golangci.yml failed validation — fix before linting.")
		if strings.Contains(out, "==> golangci-lint run") {
			t.Fatal("analyzers ran after invalid config")
		}
	})
	t.Run("pre_commit", func(t *testing.T) {
		f := configFixture(t, bin, true)
		hook, err := os.ReadFile("../../.githooks/pre-commit")
		if err != nil {
			t.Fatal(err)
		}
		toolchainWrite(t, filepath.Join(f.root, "hook"), string(hook))
		toolchainWrite(t, filepath.Join(f.root, "bin/git"), `#!/bin/sh
case "$*" in
 'rev-parse --show-toplevel') echo "$FIXTURE_ROOT" ;;
 'symbolic-ref -q HEAD') echo refs/heads/main ;;
 'diff --cached --name-only --diff-filter=d -- *.go') echo probe.go ;;
 'diff --cached --name-only --diff-filter=d -z -- *.go') exit 0 ;;
 *) echo "unexpected fixture git: $*" >&2; exit 91 ;;
esac
`)
		toolchainWrite(t, filepath.Join(f.root, "bin/make"), `#!/bin/sh
case "$*" in
 '--no-print-directory -s print-golangci-lint-version') echo "$CONFIG_PIN" ;;
 lint-comment-id-leak) exit 0 ;;
 *) echo "unexpected fixture make: $*" >&2; exit 91 ;;
esac
`)
		toolchainWrite(t, filepath.Join(f.root, "bin/go"), "#!/bin/sh\n[ \"$1\" = vet ] && exit 0\nexit 91\n")
		rc, out := f.command(t, []string{"CONFIG_PIN=" + pin}, "bash", filepath.Join(f.root, "hook"))
		toolchainWant(t, rc, out, 1, "bogus_key", "ERROR: .golangci.yml failed validation.")
	})
}
