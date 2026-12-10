//go:build unix || windows

package plugin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const bundledLockChildEnv = "WEFT_TEST_BUNDLED_LOCK_CHILD"

func TestBundledLockProcessHelper(t *testing.T) {
	role := os.Getenv(bundledLockChildEnv)
	if role == "" {
		return
	}
	if role == "holder" {
		bundledExtractBeforeReplaceHook = func(string) {
			_, _ = fmt.Fprintln(os.Stdout, "holding bundled lock")
			_, _ = io.Copy(io.Discard, os.Stdin)
			t.Fatal("holder's input closed before process termination")
		}
	}
	pluginDir, manifest, inventory := bundledPluginFixture(t)
	if _, err := materializeOne(nil, pluginDir, manifest, inventory); err != nil {
		t.Fatal(err)
	}
}

func startBundledLockHolder(t *testing.T) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	t.Cleanup(cancel)
	cmd := bundledLockChild(t, ctx, "holder")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	// Keep stdin open until the child is killed so its hook cannot return.
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	running := true
	stop := func() {
		if !running {
			return
		}
		running = false
		killErr := cmd.Process.Kill()
		waitErr := cmd.Wait()
		if killErr != nil {
			t.Errorf("killing bundled lock holder: %v", killErr)
		}
		var exit *exec.ExitError
		if !errors.As(waitErr, &exit) {
			t.Errorf("expected killed holder to exit unsuccessfully, got %v", waitErr)
		}
	}
	t.Cleanup(stop)
	ready := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdout).ReadString('\n')
		ready <- strings.TrimSpace(line)
	}()
	select {
	case line := <-ready:
		if line != "holding bundled lock" {
			t.Fatalf("holder did not reach the extraction hook: %q", line)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for bundled lock holder: %v", ctx.Err())
	}
	return stop
}

func bundledLockChild(t *testing.T, ctx context.Context, role string) *exec.Cmd {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestBundledLockProcessHelper$")
	cmd.Env = append(cmd.Environ(), bundledLockChildEnv+"="+role)
	return cmd
}

func runBundledLockContender(t *testing.T) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	output, err := bundledLockChild(t, ctx, "contender").CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("bundled lock contender exceeded its watchdog: %v\n%s", ctx.Err(), output)
	}
	return string(output), err
}

func bundledLockProcessFixture(t *testing.T) (lockPath, versionDir string) {
	t.Helper()
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := bundledCacheOverrideFixture(t)
	pluginDir, manifest, inventory := bundledPluginFixture(t)
	requireBundledRuntimeBinary(t, pluginDir, manifest)
	_, short := requireBundledPayloadDigest(t, pluginDir, manifest, inventory)
	return bundledLockPath(root, manifest.Name), pluginContentVersionDir(root, manifest.Name, manifest.Version, short)
}

func TestMaterializeBundled_LiveHolderTimesOut(t *testing.T) {
	lockPath, versionDir := bundledLockProcessFixture(t)
	stopHolder := startBundledLockHolder(t)

	// Age the inode across the old lease threshold. The live process must
	// retain its kernel lock regardless of file timestamps.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(lockPath, old, old); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	output, err := runBundledLockContender(t)
	var exit *exec.ExitError
	want := fmt.Sprintf("timed out acquiring bundled plugin lock %q", lockPath)
	if !errors.As(err, &exit) || !strings.Contains(output, want) {
		t.Fatalf("live holder did not exclude contender: %v\n%s", err, output)
	}
	if elapsed := time.Since(start); elapsed < bundledLockWaitTimeout {
		t.Fatalf("contender gave up before the wait budget elapsed: %v", elapsed)
	}
	assertPathMissing(t, versionDir)
	stopHolder()
}

func TestMaterializeBundled_AcquiresAfterHolderProcessDies(t *testing.T) {
	lockPath, versionDir := bundledLockProcessFixture(t)
	stopHolder := startBundledLockHolder(t)
	before, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	assertPathMissing(t, versionDir)
	stopHolder()

	if output, err := runBundledLockContender(t); err != nil {
		t.Fatalf("contender could not acquire after holder process died: %v\n%s", err, output)
	}
	after, err := os.Stat(lockPath)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("recovery did not preserve the lock file: %v", err)
	}
	pluginDir, manifest, inventory := bundledPluginFixture(t)
	digest, _ := requireBundledPayloadDigest(t, pluginDir, manifest, inventory)
	if valid, err := verifiedBundledCache(pluginDir, manifest, versionDir, inventory, digest); err != nil || !valid {
		t.Fatalf("contender did not publish a verified bundle: valid=%v err=%v", valid, err)
	}
}
