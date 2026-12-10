//go:build unix

package hostlifetime

import (
	"context"
	"errors"
	"fmt"
	"golang.org/x/sys/unix"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestLifetimeProcess(t *testing.T) {
	role := os.Getenv("GO_HOST_LIFETIME_ROLE")
	if role == "" {
		return
	}
	err := Run(context.Background(), func(ctx context.Context) error {
		if os.Getenv(Env) != "" {
			return errors.New("lifetime boot environment leaked into initialization")
		}
		// The originally inherited descriptor must be closed before initialization.
		if _, _, errno := syscall.Syscall(syscall.SYS_FCNTL, 3, syscall.F_GETFD, 0); errno != syscall.EBADF {
			return errors.New("inherited lifetime descriptor was not consumed")
		}
		if _, err := fmt.Fprintln(os.Stdout, "initialized"); err != nil {
			return err
		}
		switch role {
		case "normal":
			return nil
		case "busy":
			for {
				time.Sleep(time.Hour)
			}
		case "cleanup":
			defer func() {
				for {
					time.Sleep(time.Hour)
				}
			}()
			<-ctx.Done()
			return ctx.Err()
		default:
			<-ctx.Done()
			return nil
		}
	}, 25*time.Millisecond)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func TestLifetimeLossStopsBusyInitialization(t *testing.T) {
	for _, role := range []string{"normal", "cooperative", "busy", "cleanup"} {
		t.Run(role, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Close(); _ = writer.Close() }()
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			cmd := exec.Command(exe, "-test.run=^TestLifetimeProcess$")
			cmd.Env = append(os.Environ(), "HOME="+home, "WEFT_HOME="+filepath.Join(home, ".weft"), Env+"=3", "GO_HOST_LIFETIME_ROLE="+role)
			cmd.ExtraFiles = []*os.File{reader}
			output, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			// Readiness, not a wall-clock race, proves the run is busy before host loss.
			pipe, ok := output.(*os.File)
			if !ok {
				t.Fatal("stdout is not a pollable pipe")
			}
			if err := pipe.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			line := make([]byte, len("initialized\n"))
			_, readErr := io.ReadFull(output, line)
			if readErr != nil || string(line) != "initialized\n" {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				t.Fatalf("initialization failed before lifetime observation: %q %v", line, readErr)
			}
			if role != "normal" {
				_ = writer.Close()
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			select {
			case err := <-done:
				if (role == "cooperative" || role == "normal") && err != nil {
					t.Fatal(err)
				}
				if role != "cooperative" && role != "normal" {
					var exit *exec.ExitError
					if !errors.As(err, &exit) || exit.ExitCode() != 1 {
						t.Fatalf("watchdog exit=%v", err)
					}
				}
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Fatal("host loss did not terminate busy child")
			}
		})
	}
}

func TestLifetimeInvalidDescriptor(t *testing.T) {
	for _, value := range []string{"bad", "-1", "0", strconv.Itoa(1 << 20)} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(Env, value)
			called := false
			err := Run(context.Background(), func(context.Context) error { called = true; return nil }, time.Second)
			if err == nil || called {
				t.Fatalf("invalid descriptor admitted: err=%v called=%v", err, called)
			}
			if os.Getenv(Env) != "" {
				t.Error("boot key not consumed")
			}
		})
	}
}
func TestLifetimeStandalone(t *testing.T) {
	t.Setenv(Env, "")
	want := errors.New("run result")
	if err := Run(context.Background(), func(context.Context) error { return want }, time.Second); !errors.Is(err, want) {
		t.Fatal(err)
	}
}

func TestConsumedLifetimeReaderSupportsCancellation(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	fd, err := unix.FcntlInt(reader.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(Env, strconv.Itoa(fd))
	f, err := consume()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := f.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("monitor cannot cancel its pending read: %v", err)
	}
}

func TestMonitorDescriptorDoesNotReachHelpers(t *testing.T) {
	if value := os.Getenv("GO_LIFETIME_INSPECT_FD"); value != "" {
		if os.Getenv(Env) != "" {
			t.Fatal("helper inherited lifetime boot key")
		}
		fd, err := strconv.Atoi(value)
		if err != nil {
			t.Fatal(err)
		}
		var stat syscall.Stat_t
		if err := syscall.Fstat(fd, &stat); err == nil && stat.Mode&syscall.S_IFMT == syscall.S_IFIFO {
			t.Fatal("helper inherited monitor descriptor")
		}
		return
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	fd, err := unix.FcntlInt(reader.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(Env, strconv.Itoa(fd))
	monitor, err := consume()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = monitor.Close() }()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestMonitorDescriptorDoesNotReachHelpers$")
	home := t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+home, "WEFT_HOME="+filepath.Join(home, ".weft"), "GO_LIFETIME_INSPECT_FD="+strconv.FormatUint(uint64(monitor.Fd()), 10))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("helper exec: %v %s", err, out)
	}
}
