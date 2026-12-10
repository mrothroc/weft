//go:build unix

package cliartifact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// shimExecHangGuard is a liveness bound, not a promptness assertion. macOS
// first-exec admission for a fresh binary can take seconds (Gatekeeper's
// network check has a roughly 3 s timeout; observed admission reached 3.44 s).
// The immutable entry-ticket ceiling and depth checks bound recursion.
const shimExecHangGuard = 30 * time.Second

// No census is used. Every probe has its own group, a hard deadline, an
// unconditional group kill on both exits, and exactly one Wait/reap.
func checkShimGroupKill(t *testing.T) {
	t.Helper()
	cmd := exec.Command("sleep", "1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("BLOCKED: start group-kill preflight: %v", err)
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
	if err != nil {
		t.Fatalf("BLOCKED: syscall.Kill(-%d, SIGKILL): %v", cmd.Process.Pid, err)
	}
}
func runBoundedShim(t *testing.T, binary string, environment []string) (string, error, bool) {
	t.Helper()
	cmd := exec.Command(binary, "env", "-json", "GOROOT")
	cmd.Env = environment
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("BLOCKED: start bounded shim: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(shimExecHangGuard)
	defer timer.Stop()
	expired := false
	var result error
	select {
	case result = <-done:
	case <-timer.C:
		expired = true
	}
	// Mandatory even on successful completion: reap is not a descendant drain.
	killErr := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if expired {
		result = <-done
	}
	if killErr != nil && !errors.Is(killErr, syscall.ESRCH) {
		t.Fatalf("BLOCKED: syscall.Kill(-%d, SIGKILL): %v", cmd.Process.Pid, killErr)
	}
	if expired {
		t.Fatalf("BLOCKED: shim did not finish within %s exec-admission hang guard: %s", shimExecHangGuard, output.String())
	}
	t.Logf("bounded shim completed: deadline=%v err=%v", expired, result)
	return output.String(), result, expired
}

type shimProbeFixture struct{ owner, shim, directory, realGo, goSHA, ownerSHA, goroot string }

func newShimProbeFixture(t *testing.T) shimProbeFixture {
	t.Helper()
	owner := guardedOwnerArtifact(t)
	realGo, selectionErr := capturedRealGoPath(t.Context())
	if selectionErr != nil {
		t.Fatal(selectionErr)
	}
	realGo, err := filepath.EvalSymlinks(realGo)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := captureGoExecutable(t.Context(), artifacts.root, realGo)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp(t.TempDir(), "weft-build-context-probe-")
	if err != nil {
		t.Fatal(err)
	}
	owned, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owned.Close() }()
	raw, err := os.ReadFile(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := owned.WriteFile("go", raw, 0700); err != nil {
		t.Fatal(err)
	}
	if err := owned.WriteFile("observe-depth", []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := owned.WriteFile("depth", []byte("0"), 0600); err != nil {
		t.Fatal(err)
	}
	return shimProbeFixture{owner: owner, shim: filepath.Join(directory, "go"), directory: directory, realGo: selected.path, goSHA: selected.digest, ownerSHA: bytesDigest(raw), goroot: selected.goroot}
}
func (f shimProbeFixture) record(t *testing.T, path, digest string) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"Schema": 1, "GoPath": path, "GoSHA": digest, "OwnerSHA": f.ownerSHA})
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(f.directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := root.WriteFile("go-owner.json", raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func (f shimProbeFixture) env() []string {
	env := []string{}
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if name == realGoEnv || name == shimEnv || name == contextEnv || name == "GO_WEFT_CLI_GO_RECURSION" || name == "GOCACHE" || name == "GOMODCACHE" {
			continue
		}
		env = append(env, entry)
	}
	env = replaceEnv(env, "PATH", f.directory+string(os.PathListSeparator)+os.Getenv("PATH"))
	return replaceEnv(env, "GO_TELEMETRY_CHILD", "2")
}
func (f shimProbeFixture) depth(t *testing.T) int {
	t.Helper()
	root, err := os.OpenRoot(f.directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	raw, err := root.ReadFile("depth")
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("observed shim depth=%d (census coordinator-owned)", n)
	if n > 1 {
		t.Fatalf("shim depth exceeded one: %d", n)
	}
	return n
}
func testGoShimBinding(t *testing.T) {
	checkShimGroupKill(t)
	t.Run("scrubbed_binding", func(t *testing.T) {
		f := newShimProbeFixture(t)
		f.record(t, f.realGo, f.goSHA)
		out, err, expired := runBoundedShim(t, f.shim, f.env())
		if expired {
			t.Fatalf("shim exceeded hard deadline: %s", out)
		}
		if err != nil {
			t.Fatalf("recoverable binding did not run real Go: %v: %s", err, out)
		}
		var values map[string]string
		if err := json.Unmarshal([]byte(out), &values); err != nil || values["GOROOT"] != f.goroot {
			t.Fatalf("wrong real GOROOT: %v: %s", err, out)
		}
		if f.depth(t) != 1 {
			t.Fatal("fixed shim did not record depth one")
		}
	})
	t.Run("missing_binding", func(t *testing.T) {
		f := newShimProbeFixture(t)
		out, err, expired := runBoundedShim(t, f.shim, f.env())
		if expired || err == nil || !strings.Contains(out, "unsupported_test_build_configuration") {
			t.Fatalf("missing binding did not refuse promptly: deadline=%v err=%v output=%s", expired, err, out)
		}
		f.depth(t)
	})
	t.Run("tampered_binding", testTamperedGoBinding)
	t.Run("self_binding", func(t *testing.T) {
		f := newShimProbeFixture(t)
		f.record(t, f.shim, f.ownerSHA)
		out, err, expired := runBoundedShim(t, f.shim, f.env())
		if expired || err == nil || !strings.Contains(out, "owner executable") {
			t.Fatalf("self exclusion was not the refusing guard: deadline=%v err=%v output=%s", expired, err, out)
		}
		f.depth(t)
	})
	t.Run("marker", func(t *testing.T) {
		f := newShimProbeFixture(t)
		f.record(t, f.realGo, f.goSHA)
		env := replaceEnv(f.env(), "GO_WEFT_CLI_GO_RECURSION", f.ownerSHA+":1")
		out, err, expired := runBoundedShim(t, f.shim, env)
		if expired || err == nil || !strings.Contains(out, "recursion marker") {
			t.Fatalf("recursion marker not enforced: deadline=%v err=%v output=%s", expired, err, out)
		}
		f.depth(t)
	})
	t.Run("top_owner_skips_copy", func(t *testing.T) {
		f := newShimProbeFixture(t)
		// A non-shim-named directory proves digest exclusion, independently of
		// the dedicated shim-directory exclusion.
		copyDir := t.TempDir()
		raw, err := os.ReadFile(f.owner)
		if err != nil {
			t.Fatal(err)
		}
		root, err := os.OpenRoot(copyDir)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		if err := root.WriteFile("go", raw, 0700); err != nil {
			t.Fatal(err)
		}
		env := replaceEnv(f.env(), "PATH", copyDir+string(os.PathListSeparator)+filepath.Dir(f.realGo))
		out, err, expired := runBoundedShim(t, f.owner, env)
		if expired || err != nil || !strings.Contains(out, fmt.Sprintf("%q", f.goroot)) {
			t.Fatalf("top owner failed self-exclusion: deadline=%v err=%v output=%s", expired, err, out)
		}
	})
}
