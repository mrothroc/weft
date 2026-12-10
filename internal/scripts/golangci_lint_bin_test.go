package scripts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// requiredToolchain is the repository's toolchain directive, the oldest Go a
// pinned linter may be built with.
func requiredToolchain(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../go.work")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(line, "toolchain "); ok {
			return strings.TrimSpace(v)
		}
	}
	t.Fatal("go.work has no toolchain directive")
	return ""
}

// lintPinFixture is the repository pin and the module sum recorded for it.
func lintPinFixture(t *testing.T) (pin, sum string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "make", "-C", "../..", "--no-print-directory", "-s", "print-golangci-lint-version").Output()
	if err != nil {
		t.Fatalf("cannot read linter pin: %v", err)
	}
	pin = strings.TrimSpace(string(out))
	data, err := os.ReadFile("golangci-lint.sum")
	if err != nil {
		t.Fatalf("cannot read the recorded linter checksums: %v", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == pin {
			return pin, f[1]
		}
	}
	t.Fatalf("no recorded module sum for pin %s", pin)
	return "", ""
}

type lintBinRun struct {
	stdout, stderr string
	code           int
}

// runLintBin runs the real helper with a private cache and a PATH whose first
// entry holds a different golangci-lint.
func runLintBin(t *testing.T, cache, pathDir string, args ...string) lintBinRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", append([]string{"golangci-lint-bin"}, args...)...)
	cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+cache, "PATH="+pathDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return lintBinRun{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

func writeFakeLinter(t *testing.T, path, tag string) []byte {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte("#!/bin/sh\necho '" + tag + "'\n")
	if err := os.WriteFile(path, body, 0o700); err != nil {
		t.Fatal(err)
	}
	return body
}

func ambientLinter(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFakeLinter(t, filepath.Join(dir, "golangci-lint"), "ambient")
	return dir
}

// pinnedInstall places a fake binary and its receipt where the helper's dir
// subcommand says the pinned install lives.
func pinnedInstall(t *testing.T, cache, pin, sum string) (bin string, body []byte) {
	t.Helper()
	dir := runLintBin(t, cache, t.TempDir(), "dir", pin)
	if dir.code != 0 {
		t.Fatalf("dir: %+v", dir)
	}
	bin = filepath.Join(strings.TrimSpace(dir.stdout), "golangci-lint")
	body = writeFakeLinter(t, bin, "pinned")
	digest := sha256.Sum256(body)
	writeReceipt(t, bin, sum, hex.EncodeToString(digest[:]))
	return bin, body
}

func writeReceipt(t *testing.T, bin, sum, digest string) {
	t.Helper()
	writeReceiptBuiltWith(t, bin, sum, digest, requiredToolchain(t))
}

func writeReceiptBuiltWith(t *testing.T, bin, sum, digest, goVersion string) {
	t.Helper()
	receipt := "module_sum=" + sum + "\nbinary_sha256=" + digest + "\n"
	if goVersion != "" {
		receipt += "go_version=" + goVersion + "\n"
	}
	if err := os.WriteFile(bin+".receipt", []byte(receipt), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLintBinNeverFallsBackToPATH(t *testing.T) {
	pin, _ := lintPinFixture(t)
	got := runLintBin(t, t.TempDir(), ambientLinter(t), "resolve", pin)
	if got.code != 3 || got.stdout != "" {
		t.Fatalf("with nothing installed and another golangci-lint first on PATH, resolve = %+v; want exit 3 (absent) and no path", got)
	}
}

// Gate hosts have pointed at a linter by other means: a gate driver that
// prepends the old unkeyed install dir to PATH, and a downstream consumer's
// tooling that exports GOLANGCI_LINT_BIN. Neither may stand in for the
// verified install.
func TestLintBinIgnoresHostOverrides(t *testing.T) {
	pin, _ := lintPinFixture(t)
	cache := t.TempDir()
	old := filepath.Join(cache, "weft", "golangci-lint-"+pin, "bin")
	writeFakeLinter(t, filepath.Join(old, "golangci-lint"), "unkeyed")
	t.Setenv("GOLANGCI_LINT_BIN", filepath.Join(ambientLinter(t), "golangci-lint"))
	got := runLintBin(t, cache, old, "resolve", pin)
	if got.code != 3 || got.stdout != "" {
		t.Fatalf("with only the old unkeyed install on PATH and GOLANGCI_LINT_BIN set, resolve = %+v; want exit 3 (absent)", got)
	}
}

func TestLintBinResolvesThePinnedInstallOverPATH(t *testing.T) {
	pin, sum := lintPinFixture(t)
	cache := t.TempDir()
	bin, _ := pinnedInstall(t, cache, pin, sum)
	got := runLintBin(t, cache, ambientLinter(t), "resolve", pin)
	if got.code != 0 || strings.TrimSpace(got.stdout) != bin {
		t.Fatalf("resolve = %+v; want the pinned install %s", got, bin)
	}
}

func TestLintBinInstallDirIsKeyedByVersionAndChecksum(t *testing.T) {
	pin, sum := lintPinFixture(t)
	got := runLintBin(t, t.TempDir(), t.TempDir(), "dir", pin)
	if got.code != 0 {
		t.Fatalf("dir: %+v", got)
	}
	dir := strings.TrimSpace(got.stdout)
	if !strings.Contains(dir, "golangci-lint-"+pin+"-") || strings.Contains(dir, sum) {
		t.Fatalf("install dir %q must name the version and a checksum key, not embed the raw sum", dir)
	}
}

func TestLintBinRefusesAnUnverifiedInstall(t *testing.T) {
	pin, sum := lintPinFixture(t)
	for name, spoil := range map[string]func(t *testing.T, bin string, body []byte){
		"tampered binary": func(t *testing.T, bin string, _ []byte) {
			writeFakeLinter(t, bin, "replaced")
		},
		"receipt for another module": func(t *testing.T, bin string, body []byte) {
			digest := sha256.Sum256(body)
			writeReceipt(t, bin, "h1:"+strings.Repeat("A", 43)+"=", hex.EncodeToString(digest[:]))
		},
		"missing receipt": func(t *testing.T, bin string, _ []byte) {
			if err := os.Remove(bin + ".receipt"); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cache := t.TempDir()
			bin, body := pinnedInstall(t, cache, pin, sum)
			spoil(t, bin, body)
			got := runLintBin(t, cache, ambientLinter(t), "resolve", pin)
			if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, "make install-golangci-lint") {
				t.Fatalf("resolve = %+v; want a refusal (exit 1) naming the reinstall command and no path", got)
			}
		})
	}
}

func TestLintBinRefusesAPinWithNoRecordedChecksum(t *testing.T) {
	got := runLintBin(t, t.TempDir(), t.TempDir(), "resolve", "v0.0.1")
	if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, "golangci-lint.sum") {
		t.Fatalf("resolve for an unrecorded pin = %+v; want exit 2 naming the checksum file", got)
	}
}

// installWithGo runs the helper's install with a stub go first on PATH that
// reports sum for the pinned module and records whether a build was attempted.
func installWithGo(t *testing.T, pin, reported string) (lintBinRun, string, string) {
	t.Helper()
	cache, stub := t.TempDir(), t.TempDir()
	built := filepath.Join(stub, "built")
	src := t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in\n  mod) printf '{\"Path\":\"github.com/golangci/golangci-lint/v2\",\"Version\":\"" + pin + "\",\"Sum\":\"" + reported + "\",\"Dir\":\"" + src + "\"}\\n' ;;\n  install) : > '" + built + "'; mkdir -p \"$GOBIN\"; printf '#!/bin/sh\\necho stub-built %s\\n' $$ > \"$GOBIN/golangci-lint\"; chmod +x \"$GOBIN/golangci-lint\" ;;\n  version) printf '%s: " + requiredToolchain(t) + "\\n' \"$2\" ;;\n  *) exit 0 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(stub, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return runLintBin(t, cache, stub, "install", pin), cache, built
}

func TestLintBinInstallRefusesAModuleWhoseSumDiffersFromThePin(t *testing.T) {
	pin, _ := lintPinFixture(t)
	got, cache, built := installWithGo(t, pin, "h1:"+strings.Repeat("B", 43)+"=")
	if got.code != 1 || !strings.Contains(got.stderr, "golangci-lint.sum") {
		t.Fatalf("install of a module with the wrong sum = %+v; want a refusal naming the checksum file", got)
	}
	if _, err := os.Stat(built); err == nil {
		t.Fatal("install built a module whose sum differs from the pin")
	}
	if resolve := runLintBin(t, cache, t.TempDir(), "resolve", pin); resolve.code != 3 {
		t.Fatalf("a refused install left something resolvable: %+v", resolve)
	}
}

func TestLintBinInstallRecordsAVerifiedBinary(t *testing.T) {
	pin, sum := lintPinFixture(t)
	got, cache, built := installWithGo(t, pin, sum)
	if got.code != 0 {
		t.Fatalf("install of the recorded module = %+v", got)
	}
	if _, err := os.Stat(built); err != nil {
		t.Fatalf("install did not build the verified module: %v", err)
	}
	resolve := runLintBin(t, cache, ambientLinter(t), "resolve", pin)
	dir := runLintBin(t, cache, t.TempDir(), "dir", pin)
	root := filepath.Dir(strings.TrimSpace(dir.stdout))
	if resolve.code != 0 || filepath.Dir(filepath.Dir(strings.TrimSpace(resolve.stdout))) != root {
		t.Fatalf("resolve after install = %+v; want a build under the keyed install %s", resolve, root)
	}
	receipt, err := os.ReadFile(strings.TrimSpace(resolve.stdout) + ".receipt")
	if err != nil || !strings.Contains(string(receipt), "module_sum="+sum+"\n") {
		t.Fatalf("receipt %q %v does not record the module sum", receipt, err)
	}
}

// writeStubGo writes a go stub that reports sum for the pinned module and
// builds a binary unique to the calling process; with fail set, any call fails.
func writeStubGo(t *testing.T, pin, sum string, fail bool) string {
	t.Helper()
	return writeStubGoBuilding(t, sum, fail, requiredToolchain(t))
}

// writeStubGoBuilding is writeStubGo whose builds report goVersion as their
// build Go; it also records each install call in the stub dir.
func writeStubGoBuilding(t *testing.T, sum string, fail bool, goVersion string) string {
	t.Helper()
	stub := t.TempDir()
	script := "#!/bin/sh\nexit 97\n"
	if !fail {
		script = "#!/bin/sh\ncase \"$1\" in\n  mod) printf '{\"Sum\":\"" + sum + "\"}\\n' ;;\n  install) : >> '" + stub + "/installs'; mkdir -p \"$GOBIN\"; printf '#!/bin/sh\\necho build %s\\n' $$ > \"$GOBIN/golangci-lint\"; chmod +x \"$GOBIN/golangci-lint\" ;;\n  version) printf '%s: " + goVersion + "\\n' \"$2\" ;;\n  *) exit 0 ;;\nesac\n"
	}
	if err := os.WriteFile(filepath.Join(stub, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return stub
}

// A gate driver installs before every make check: with a verified install
// present, install only verifies it, needs no go or network, and exits 0.
func TestLintBinInstallIsIdempotent(t *testing.T) {
	pin, sum := lintPinFixture(t)
	cache := t.TempDir()
	if got := runLintBin(t, cache, writeStubGo(t, pin, sum, false), "install", pin); got.code != 0 {
		t.Fatalf("first install: %+v", got)
	}
	before := runLintBin(t, cache, t.TempDir(), "resolve", pin)
	again := runLintBin(t, cache, writeStubGo(t, pin, sum, true), "install", pin)
	if again.code != 0 || !strings.Contains(again.stdout, "already installed and verified") {
		t.Fatalf("second install with a verified install present = %+v; want exit 0 without calling go", again)
	}
	if after := runLintBin(t, cache, t.TempDir(), "resolve", pin); after.code != 0 || after.stdout != before.stdout {
		t.Fatalf("idempotent install changed the resolved build: %q -> %+v", before.stdout, after)
	}
}

// Concurrent installs of different builds into one keyed cache, with readers
// resolving throughout: every install succeeds, and a reader sees either no
// install or a verified one, never a binary paired with another build's receipt.
func TestLintBinConcurrentInstallsNeverExposeAMismatch(t *testing.T) {
	pin, sum := lintPinFixture(t)
	cache := t.TempDir()
	stub := writeStubGo(t, pin, sum, false)
	done := make(chan lintBinRun, 4)
	for i := 0; i < 4; i++ {
		go func() { done <- runLintBin(t, cache, stub, "install", pin) }()
	}
	stop := make(chan struct{})
	refusals := make(chan lintBinRun, 1000)
	readers := make(chan struct{})
	go func() {
		defer close(readers)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if got := runLintBin(t, cache, t.TempDir(), "resolve", pin); got.code != 0 && got.code != 3 {
				refusals <- got
			}
		}
	}()
	for i := 0; i < 4; i++ {
		if got := <-done; got.code != 0 {
			t.Errorf("concurrent install: %+v", got)
		}
	}
	close(stop)
	<-readers
	close(refusals)
	for got := range refusals {
		t.Errorf("a reader saw an unverifiable install during concurrent installs: %+v", got)
	}
	if got := runLintBin(t, cache, t.TempDir(), "resolve", pin); got.code != 0 {
		t.Fatalf("after concurrent installs, resolve = %+v", got)
	}
}

// A host whose plain bin directory (the earlier layout) no longer verifies is
// repaired by install: the directory becomes the symlink to a verified build.
func TestLintBinInstallReplacesAnUnverifiedPlainDir(t *testing.T) {
	pin, sum := lintPinFixture(t)
	cache := t.TempDir()
	bin, _ := pinnedInstall(t, cache, pin, sum)
	writeFakeLinter(t, bin, "replaced")
	if got := runLintBin(t, cache, writeStubGo(t, pin, sum, false), "install", pin); got.code != 0 {
		t.Fatalf("install over an unverified plain dir: %+v", got)
	}
	if info, err := os.Lstat(filepath.Dir(bin)); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("bin is not the build symlink after install: %v %v", info, err)
	}
	if got := runLintBin(t, cache, t.TempDir(), "resolve", pin); got.code != 0 {
		t.Fatalf("resolve after repair = %+v", got)
	}
}

// A linter built by a Go older than the repository toolchain cannot load its
// packages. resolve refuses it, naming both versions and the reinstall command.
func TestLintBinRefusesALinterBuiltByAnOlderGo(t *testing.T) {
	pin, sum := lintPinFixture(t)
	required := requiredToolchain(t)
	for name, goVersion := range map[string]string{"older": "go1.20.14", "missing": ""} {
		t.Run(name, func(t *testing.T) {
			cache := t.TempDir()
			bin, body := pinnedInstall(t, cache, pin, sum)
			digest := sha256.Sum256(body)
			writeReceiptBuiltWith(t, bin, sum, hex.EncodeToString(digest[:]), goVersion)
			got := runLintBin(t, cache, t.TempDir(), "resolve", pin)
			if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, required) || !strings.Contains(got.stderr, "make install-golangci-lint") {
				t.Fatalf("resolve of a linter built with %q = %+v; want exit 1 naming %s and the reinstall command", goVersion, got, required)
			}
			if goVersion != "" && !strings.Contains(got.stderr, goVersion) {
				t.Fatalf("refusal does not name the build Go %s: %s", goVersion, got.stderr)
			}
		})
	}
}

func TestLintBinAcceptsALinterBuiltByTheSameOrNewerGo(t *testing.T) {
	pin, sum := lintPinFixture(t)
	for _, goVersion := range []string{requiredToolchain(t), "go1.99.0"} {
		cache := t.TempDir()
		bin, body := pinnedInstall(t, cache, pin, sum)
		digest := sha256.Sum256(body)
		writeReceiptBuiltWith(t, bin, sum, hex.EncodeToString(digest[:]), goVersion)
		if got := runLintBin(t, cache, t.TempDir(), "resolve", pin); got.code != 0 {
			t.Fatalf("resolve of a linter built with %s = %+v; want it accepted", goVersion, got)
		}
	}
}

// install rebuilds a linter built by an older Go instead of keeping it.
func TestLintBinInstallRebuildsALinterBuiltByAnOlderGo(t *testing.T) {
	pin, sum := lintPinFixture(t)
	cache := t.TempDir()
	bin, body := pinnedInstall(t, cache, pin, sum)
	digest := sha256.Sum256(body)
	writeReceiptBuiltWith(t, bin, sum, hex.EncodeToString(digest[:]), "go1.20.14")
	stub := writeStubGoBuilding(t, sum, false, requiredToolchain(t))
	got := runLintBin(t, cache, stub, "install", pin)
	if got.code != 0 || strings.Contains(got.stdout, "already installed") {
		t.Fatalf("install over a linter built by an older Go = %+v; want a rebuild", got)
	}
	if _, err := os.Stat(filepath.Join(stub, "installs")); err != nil {
		t.Fatalf("install did not rebuild: %v", err)
	}
	if after := runLintBin(t, cache, t.TempDir(), "resolve", pin); after.code != 0 {
		t.Fatalf("resolve after the rebuild = %+v", after)
	}
}

// A rebuild that still reports an older Go is refused, not installed.
func TestLintBinInstallRefusesABuildByAnOlderGo(t *testing.T) {
	pin, sum := lintPinFixture(t)
	cache := t.TempDir()
	got := runLintBin(t, cache, writeStubGoBuilding(t, sum, false, "go1.20.14"), "install", pin)
	if got.code == 0 || !strings.Contains(got.stderr, "go1.20.14") {
		t.Fatalf("install whose build reports go1.20.14 = %+v; want a refusal naming it", got)
	}
	if resolve := runLintBin(t, cache, t.TempDir(), "resolve", pin); resolve.code != 3 {
		t.Fatalf("a refused build was left resolvable: %+v", resolve)
	}
}

// Hosts installed before receipts recorded the build Go hold bin.<sha> builds
// whose receipt lacks it. A rebuild with the same Go is byte-identical, so
// install must replace that unverifiable build rather than keep refusing it.
func TestLintBinInstallReplacesAnIdenticalBuildWithAnOldReceipt(t *testing.T) {
	pin, sum := lintPinFixture(t)
	cache, stub := t.TempDir(), t.TempDir()
	script := "#!/bin/sh\ncase \"$1\" in\n  mod) printf '{\"Sum\":\"" + sum + "\"}\\n' ;;\n  install) mkdir -p \"$GOBIN\"; printf '#!/bin/sh\\necho fixed\\n' > \"$GOBIN/golangci-lint\"; chmod +x \"$GOBIN/golangci-lint\" ;;\n  version) printf '%s: " + requiredToolchain(t) + "\\n' \"$2\" ;;\n  *) exit 0 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(stub, "go"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := runLintBin(t, cache, stub, "install", pin); got.code != 0 {
		t.Fatalf("first install: %+v", got)
	}
	resolved := strings.TrimSpace(runLintBin(t, cache, t.TempDir(), "resolve", pin).stdout)
	receipts, err := filepath.Glob(filepath.Join(cache, "weft", "golangci-lint-*", "bin.*", "golangci-lint.receipt"))
	if err != nil || len(receipts) != 1 || receipts[0] != resolved+".receipt" {
		t.Fatalf("installed receipts %v (%v), want the one beside %s", receipts, err, resolved)
	}
	// Rewrite it through the cache root, so the edit cannot leave the cache.
	rel, err := filepath.Rel(cache, receipts[0])
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(cache)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(rel)
	if err != nil {
		t.Fatal(err)
	}
	old := strings.Join(slices.DeleteFunc(strings.Split(string(data), "\n"), func(l string) bool { return strings.HasPrefix(l, "go_version=") }), "\n")
	if err := root.WriteFile(rel, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runLintBin(t, cache, t.TempDir(), "resolve", pin); got.code != 1 {
		t.Fatalf("instrument failure: the old-style receipt still verified: %+v", got)
	}
	if got := runLintBin(t, cache, stub, "install", pin); got.code != 0 {
		t.Fatalf("install over an identical build with an old receipt = %+v", got)
	}
	if got := runLintBin(t, cache, t.TempDir(), "resolve", pin); got.code != 0 || strings.TrimSpace(got.stdout) != resolved {
		t.Fatalf("resolve after replacing the old build = %+v; want the same build path %s", got, resolved)
	}
}
