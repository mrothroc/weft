//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

const (
	mismatchThreeTwo = "CPU limiter: checks on this host are running with 3 CPU slots, but this check is configured for 2 (WEFT_CHECK_CPU_SLOTS); set the same value for every repository on this host, or wait until they finish"
	mismatchTwoFour  = "CPU limiter: checks on this host are running with 2 CPU slots, but this check is configured for 4 (WEFT_CHECK_CPU_SLOTS); set the same value for every repository on this host, or wait until they finish"
	mismatchTwoThree = "CPU limiter: checks on this host are running with 2 CPU slots, but this check is configured for 3 (WEFT_CHECK_CPU_SLOTS); set the same value for every repository on this host, or wait until they finish"
)

// hold locks a namespace file through its own descriptor, as another check would.
func hold(t *testing.T, root, name string) *os.File {
	t.Helper()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := openNamespaceFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := tryLock(file); err != nil || !ok {
		t.Fatalf("hold %s: acquired=%v %v", name, ok, err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
	})
	return file
}

func putStamp(t *testing.T, root, content string) {
	t.Helper()
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "slots"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func stampOf(t *testing.T, root string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "slots")) // #nosec G304 -- reads the stamp inside this test's private namespace.
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func admit(t *testing.T, root string, configured, effective int) int {
	t.Helper()
	file, slot, err := acquire(root, configured, effective, nil)
	if err != nil {
		t.Fatalf("not admitted: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return slot
}

func refused(t *testing.T, root string, configured, effective int, want string) {
	t.Helper()
	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGTERM // a refusal must come before any wait
	file, _, err := acquire(root, configured, effective, signals)
	if file != nil {
		t.Fatalf("admitted, want refusal %q", want)
	}
	var refusal *refusal
	if !errors.As(err, &refusal) || err.Error() != want {
		t.Fatalf("got %v, want refusal %q", err, want)
	}
}

func TestStampWrittenOnFirstAdmission(t *testing.T) {
	for _, configured := range []int{2, 5} {
		root := filepath.Join(t.TempDir(), "slots")
		admit(t, root, configured, 2)
		if got, want := stampOf(t, root), "weft-check-cpu slots="+strconv.Itoa(configured)+"\n"; got != want {
			t.Fatalf("stamp %q, want %q", got, want)
		}
	}
}

func TestIdleNamespaceIsRestamped(t *testing.T) {
	for _, stale := range []string{"weft-check-cpu slots=3\n", "garbage", "weft-check-cpu slots=02\n", ""} {
		root := filepath.Join(t.TempDir(), "slots")
		putStamp(t, root, stale)
		admit(t, root, 2, 2)
		if got := stampOf(t, root); got != "weft-check-cpu slots=2\n" {
			t.Fatalf("stale %q left %q", stale, got)
		}
	}
}

func TestHeldSlotUnderAnotherCountRefuses(t *testing.T) {
	t.Run("stamped", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots")
		putStamp(t, root, "weft-check-cpu slots=3\n")
		hold(t, root, "1")
		refused(t, root, 2, 2, mismatchThreeTwo)
	})
	t.Run("legacy holder without a stamp", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots")
		hold(t, root, "0")
		refused(t, root, 4, 2, mismatchTwoFour)
	})
	t.Run("holder numbered above the stamp", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots")
		putStamp(t, root, "weft-check-cpu slots=2\n")
		hold(t, root, "5")
		refused(t, root, 3, 3, mismatchTwoThree)
	})
	t.Run("malformed stamp", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots")
		putStamp(t, root, "weft-check-cpu slots=two\n")
		hold(t, root, "0")
		refused(t, root, 2, 2, "CPU limiter: unreadable slot stamp in "+root+"; it is rewritten when no check holds a slot")
	})
}

func TestMatchingHolderAdmitsWithoutRestamp(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slots")
	hold(t, root, "0")
	if slot := admit(t, root, 2, 2); slot != 1 {
		t.Fatalf("slot %d, want 1", slot)
	}
	if _, err := os.Lstat(filepath.Join(root, "slots")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restamped while a legacy holder ran: %v", err)
	}
}

func TestNonCanonicalNamesAreNotSlots(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slots")
	putStamp(t, root, "weft-check-cpu slots=2\n")
	for _, name := range []string{"00", "+1", "01", "x"} {
		hold(t, root, name)
	}
	admit(t, root, 3, 3)
	if got := stampOf(t, root); got != "weft-check-cpu slots=3\n" {
		t.Fatalf("stamp %q", got)
	}
	// 2^64 is a canonical decimal too large for an int.
	tooLarge := new(big.Int).Lsh(big.NewInt(1), 64).String()
	for _, name := range []string{"0", "1", "2", "00", "+1", "-1", tooLarge} {
		_, ok := slotIndex(name)
		if want := name == "0" || name == "1" || name == "2"; ok != want {
			t.Fatalf("slotIndex(%q)=%v", name, ok)
		}
	}
}

func TestSlotsStayWithinEffectiveRange(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slots")
	hold(t, root, "0")
	signals := make(chan os.Signal, 1)
	result := make(chan error, 1)
	go func() {
		file, slot, err := acquire(root, 2, 1, signals)
		if file != nil {
			err = errors.Join(errors.New("admitted to slot "+strconv.Itoa(slot)), file.Close())
		}
		result <- err
	}()
	select {
	case err := <-result:
		t.Fatalf("returned while its only slot was held: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	signals <- syscall.SIGHUP
	var interrupted *waitInterrupted
	if err := <-result; !errors.As(err, &interrupted) {
		t.Fatalf("got %v", err)
	}
}

func TestGrantOutsideTheLockRechecksTheStamp(t *testing.T) {
	// R3 reference: a slot granted first (as a blocking-wait copy does), then the stamp check.
	t.Run("only holder restamps and keeps the slot", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots")
		putStamp(t, root, "weft-check-cpu slots=2\n")
		hold(t, root, "0")
		hold(t, root, "protocol.lock")
		if err := confirmStamp(root, 4, 0); err != nil {
			t.Fatal(err)
		}
		if got := stampOf(t, root); got != "weft-check-cpu slots=4\n" {
			t.Fatalf("stamp %q", got)
		}
	})
	t.Run("another holder refuses", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots")
		putStamp(t, root, "weft-check-cpu slots=2\n")
		hold(t, root, "0")
		hold(t, root, "1")
		hold(t, root, "protocol.lock")
		err := confirmStamp(root, 4, 0)
		if err == nil || err.Error() != mismatchTwoFour {
			t.Fatalf("got %v", err)
		}
		if got := stampOf(t, root); got != "weft-check-cpu slots=2\n" {
			t.Fatalf("stamp changed to %q", got)
		}
	})
}

func TestUnsafeStampFilesAreRefused(t *testing.T) {
	t.Run("symlinked stamp", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots")
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(root, "slots")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := acquire(root, 2, 2, nil); err == nil {
			t.Fatal("followed a symlinked stamp")
		}
	})
	t.Run("readable temporary stamp", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "slots")
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "slots.tmp"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(root, "slots.tmp"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := acquire(root, 2, 2, nil); err == nil {
			t.Fatal("wrote through an unsafe slots.tmp")
		}
	})
}

func TestWaitOnProtocolLockStaysInterruptible(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := t.TempDir()
			root := filepath.Join(dir, "slots")
			hold(t, root, "protocol.lock")
			marker := filepath.Join(dir, "started")
			logPath := filepath.Join(dir, "log")
			out, err := os.Create(logPath) // #nosec G304 -- a log inside this test's t.TempDir.
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := out.Close(); err != nil {
					t.Error(err)
				}
			})
			cmd := exec.Command(os.Args[0], "-test.run=^TestCommandFixture$") // #nosec G702 -- execute this test binary with a fixed fixture selector.
			cmd.Env = append(os.Environ(), "CPU_COMMAND_FIXTURE=1", "CPU_TEST_ROOT="+root, "WEFT_CHECK_CPU_COUNT=10", "WEFT_CHECK_CPU_SLOTS_CONFIGURED=",
				"WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS=", "WEFT_CHECK_CPU_ORIGINAL_GOFLAGS=", "CPU_TEST_COMMAND=: > '"+marker+"'; exec sleep 60")
			cmd.Stdout, cmd.Stderr = out, out
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { cleanupCommand(t, cmd) })
			waitFor(t, func() bool {
				data, err := os.ReadFile(logPath) // #nosec G304 -- a log inside this test's t.TempDir.
				if err != nil {
					t.Fatal(err)
				}
				_, statErr := os.Stat(marker)
				return bytes.Contains(data, []byte("CPU slots busy")) || statErr == nil
			})
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("command started while protocol.lock was held")
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			err = cmd.Wait()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 128+int(sig) {
				t.Fatalf("exit %v, want %d", err, 128+int(sig))
			}
		})
	}
}

// A waiter must block in the kernel, not poll: polling burns a wakeup per
// interval for the whole length of a queued ~20 minute check. The admission
// counter is the seam: the old acquire loop calls admitOnce on every tick.
func TestWaiterBlocksWithoutPolling(t *testing.T) {
	root := filepath.Join(t.TempDir(), "slots")
	held := []*os.File{hold(t, root, "0"), hold(t, root, "1")}
	type acquired struct {
		file *os.File
		slot int
		err  error
	}
	done := make(chan acquired, 1)
	before := admissionAttempts.Load()
	go func() {
		file, slot, err := acquire(root, 2, 2, nil)
		done <- acquired{file, slot, err}
	}()
	time.Sleep(1500 * time.Millisecond)
	select {
	case got := <-done:
		if got.file != nil {
			_ = got.file.Close()
		}
		t.Fatalf("waiter took slot %d while both were held (err=%v)", got.slot, got.err)
	default:
	}
	if attempts := admissionAttempts.Load() - before; attempts > 1 {
		t.Fatalf("waiter made %d admission attempts in 1.5s while every slot was held; it is polling", attempts)
	}
	// Free one slot; a blocked waiter is granted it without another admission pass.
	if err := held[1].Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.slot < 0 || got.slot > 1 {
			t.Fatalf("waiter after release: slot=%d err=%v", got.slot, got.err)
		}
		if got.file != nil {
			_ = got.file.Close()
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waiter did not take the released slot")
	}
}
