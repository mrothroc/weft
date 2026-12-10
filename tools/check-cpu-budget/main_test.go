//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFlags(t *testing.T) {
	limit := func(value string, budget int) (string, int, error) {
		kept, p, err := parseFlags(value)
		if err != nil {
			return "", 0, err
		}
		if p > 0 && p < budget {
			budget = p
		}
		flags, err := renderFlags(kept, budget)
		return flags, budget, err
	}
	flags, n, err := limit("-trimpath '-ldflags=-X x=a b' -p=2", 4)
	if err != nil || n != 2 || flags != "-trimpath '-ldflags=-X x=a b' -p=2" {
		t.Fatalf("%q %d %v", flags, n, err)
	}
	for _, invalid := range []string{"-p=0", "-p nope", "-p", "'-bad"} {
		if _, _, err := limit(invalid, 4); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	for _, value := range []string{"-p 1", "-p=1 -p=8", "-p=8 -p=1"} {
		_, n, err := limit(value, 4)
		if err != nil || n != 1 {
			t.Fatalf("lost stricter limit: %d %v", n, err)
		}
	}
}

func cleanupCommand(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if cmd.ProcessState != nil {
		return
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error(err)
	}
	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Error(err)
		}
	}
}

func TestCPUFixture(t *testing.T) {
	if os.Getenv("CPU_TEST_FIXTURE") != "1" {
		return
	}
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, syscall.SIGTERM, os.Interrupt)
	file, _, err := acquire(os.Getenv("CPU_TEST_ROOT"), 2, 2, sigs)
	if err != nil {
		os.Exit(2)
	}
	if err := os.WriteFile(os.Getenv("CPU_TEST_READY"), []byte("ready"), 0600); err != nil { // #nosec G703 -- parent test supplies a marker inside its own t.TempDir.
		os.Exit(2)
	}
	<-sigs
	if err := file.Close(); err != nil {
		os.Exit(2)
	}
	os.Exit(143)
}

func waitFor(t *testing.T, predicate func() bool) {
	t.Helper()
	end := time.Now().Add(10 * time.Second)
	for time.Now().Before(end) {
		if predicate() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("fixture handshake timed out")
}

func TestSlotsAcrossProcessesAndRelease(t *testing.T) {
	root := t.TempDir()
	launch := func(name string) (*exec.Cmd, string, string) {
		ready := filepath.Join(root, name+".ready")
		log := filepath.Join(root, name+".log")
		out, err := os.Create(log)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestCPUFixture$") // #nosec G702 -- execute this test binary with a fixed fixture selector.
		cmd.Env = append(os.Environ(), "CPU_TEST_FIXTURE=1", "CPU_TEST_ROOT="+filepath.Join(root, "slots"), "CPU_TEST_READY="+ready)
		cmd.Stdout, cmd.Stderr = out, out
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			cleanupCommand(t, cmd)
			if err := out.Close(); err != nil {
				t.Error(err)
			}
		})
		return cmd, ready, log
	}
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	first, a, _ := launch("first")
	_, b, _ := launch("second")
	waitFor(t, func() bool { return exists(a) && exists(b) })
	_, c, log := launch("third")
	waitFor(t, func() bool {
		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Contains(data, []byte("CPU slots busy")) || exists(c)
	})
	if exists(c) {
		t.Fatal("third command exceeded two slots")
	}
	if err := first.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return exists(c) })
}

func TestUnsafeSlotPath(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "link")
	if err := os.Symlink(root, target); err != nil {
		t.Fatal(err)
	}
	if _, _, err := acquire(target, 2, 2, nil); err == nil {
		t.Fatal("accepted symlink slot directory")
	}
}

func TestExactExit(t *testing.T) {
	if code := supervise([]string{"sh", "-c", "exit 17"}, os.Environ(), nil); code != 17 {
		t.Fatalf("exit=%d", code)
	}
}

func TestShellBypass(t *testing.T) {
	for _, pair := range []string{"CI=true", "GITHUB_ACTIONS=true", "WEFT_CHECK_NO_CPU_LIMIT=1", "WEFT_CHECK_CPU_ACTIVE=1"} {
		cmd := exec.Command("/bin/sh", "run", "/bin/sh", "-c", "exit 13")
		cmd.Env = []string{"PATH=/nonexistent", pair}
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 13 {
			t.Fatalf("%s: %v", pair, err)
		}
	}
}

func TestBootstrapLimits(t *testing.T) {
	root := launcherShims(t, "printf '%s\\n' \"$GOMAXPROCS\" \"$GOFLAGS\" \"$WEFT_CHECK_CPU_ORIGINAL_GOFLAGS\"\n")
	cmd := exec.Command("/bin/sh", "run", "unused")
	cmd.Env = []string{"PATH=" + root + ":/usr/bin:/bin", "GOMAXPROCS=1", "GOFLAGS=-trimpath -p=1", "CPU_TEST_EXEC=" + filepath.Join(root, "probe")}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 3 || lines[0] != strconv.Itoa(1) || lines[2] != "-trimpath -p=1" {
		t.Fatalf("lost bootstrap bounds: %s", out)
	}
}

func TestCommandFixture(t *testing.T) {
	if os.Getenv("CPU_COMMAND_FIXTURE") != "1" {
		return
	}
	os.Exit(runAt([]string{"sh", "-c", os.Getenv("CPU_TEST_COMMAND")}, os.Getenv("CPU_TEST_ROOT")))
}

func TestCommandEnvironmentSignalAndSlotRelease(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestCommandFixture$") // #nosec G702 -- execute this test binary with a fixed fixture selector.
	cmd.Env = append(os.Environ(), "CPU_COMMAND_FIXTURE=1", "CPU_TEST_ROOT="+filepath.Join(root, "slots"), "WEFT_CHECK_CPU_COUNT=10", "WEFT_CHECK_CPU_SLOTS_CONFIGURED=2",
		"WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS=", "WEFT_CHECK_CPU_ORIGINAL_GOFLAGS=-trimpath -p=1",
		"CPU_TEST_COMMAND=printf '%s\\n' \"$GOMAXPROCS\" \"$GOFLAGS\" \"$WEFT_CHECK_CPU_ACTIVE\" \"${WEFT_CHECK_CPU_COUNT-unset}${WEFT_CHECK_CPU_SLOTS_CONFIGURED-unset}${WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS-unset}\" > '"+marker+"'; exec sleep 60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cleanupCommand(t, cmd) })
	waitFor(t, func() bool {
		data, err := os.ReadFile(marker)
		if errors.Is(err, os.ErrNotExist) {
			return false
		}
		if err != nil {
			t.Fatal(err)
		}
		return string(data) == "1\n-trimpath -p=1\n1\nunsetunsetunset\n"
	})
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err := cmd.Wait()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 143 {
		t.Fatalf("lost signal status: %v", err)
	}
	file, _, err := acquire(filepath.Join(root, "slots"), 2, 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSlotDescriptorInheritanceControls(t *testing.T) {
	for _, inherited := range []bool{false, true} {
		t.Run(strconv.FormatBool(inherited), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "slots")
			file, slot, err := acquire(root, 2, 2, nil)
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("/bin/sleep", "60")
			if inherited {
				cmd.ExtraFiles = []*os.File{file}
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cleanupCommand(t, cmd) })
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			probe, err := openNamespaceFile(filepath.Join(root, strconv.Itoa(slot)))
			if err != nil {
				t.Fatal(err)
			}
			acquired, err := tryLock(probe)
			if closeErr := probe.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			if err != nil {
				t.Fatal(err)
			}
			if acquired == inherited {
				t.Fatalf("descriptor inheritance observer: inherited=%v acquired=%v", inherited, acquired)
			}
		})
	}
}
