package profiletest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
)

func ExerciseCleanup(t *testing.T) {
	t.Helper()
	fixture := NewOwnerProfileFixture(t, false)
	for _, mode := range []string{"return", "error", "goexit", "panic", "cancel", "ignore-eof", "withhold-init-ack", "malformed-init-ack"} {
		t.Run(mode, func(t *testing.T) {
			NoDescendantsCleanup(t)
			f := *fixture
			var cmd *exec.Cmd
			var callErr error
			joins := 0
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			f.Selected.ParentContext = ctx
			f.Selected.CloseWithin = 100 * time.Millisecond
			f.Selected.ReadyWithin = time.Second
			f.Selected.OnJoin = func(c *exec.Cmd, _ string) { cmd = c; joins++ }
			if mode == "ignore-eof" || strings.HasSuffix(mode, "init-ack") {
				f.Selected.Fault = mode
			}
			panicked := false
			called := false

			done := make(chan struct{})
			// Emergency reap keeps the deliberately broken implementation's RED run clean.
			t.Cleanup(func() {
				if cmd != nil && cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			})
			go func() {
				defer close(done)
				defer func() {
					if value := recover(); value != nil {
						if mode != "panic" || value != "callback panic" {
							t.Errorf("unexpected provider callback panic: %v", value)
						}
						panicked = true
					}
				}()

				callErr = WithOwnerProfileProvider(t, &f, func(port ProfilePort) error {
					cmd = port.(*FramedPort).Process
					called = true
					switch mode {
					case "panic":
						panic("callback panic")
					case "cancel":
						cancel()

					case "goexit":
						runtime.Goexit()
					case "error":
						return errors.New("callback control")
					}
					return nil
				})
			}()
			<-done
			if cmd == nil || cmd.ProcessState == nil {
				t.Fatal("provider cleanup did not reap child before callback unwind completed")
			}
			if joins != 1 {
				t.Fatal("provider cleanup did not join exactly one lifetime", joins)
			}
			t.Logf("cleanup lifetime mode=%s pid=%d joins=%d", mode, cmd.Process.Pid, joins)
			if mode == "return" && (callErr != nil || !cmd.ProcessState.Success()) {
				t.Fatal("completed helper was killed before exit", callErr)
			}
			if mode == "panic" && !panicked {
				t.Fatal("provider cleanup lost panic control")
			}
			if mode == "cancel" && !errors.Is(callErr, context.Canceled) {
				t.Fatal("provider cleanup parent cancellation lost", callErr)
			}
			if mode == "ignore-eof" && !called {
				t.Fatal("provider ignored EOF did not reach real server", callErr)
			}
			if strings.HasSuffix(mode, "init-ack") && called {
				t.Fatal("owner helper malformed acknowledgement admitted", mode)
			}
			if mode == "ignore-eof" && callErr == nil {
				t.Fatal("provider cleanup ignored EOF was not cancelled")
			}
			if mode == "ignore-eof" && errors.Is(callErr, context.DeadlineExceeded) {
				t.Fatal("provider cleanup EOF grace cancellation bypassed", callErr)
			}
			if mode == "withhold-init-ack" && (callErr == nil || !strings.Contains(callErr.Error(), "readiness deadline")) {
				t.Fatal("owner helper readiness deadline bypassed", callErr)
			}
			if mode == "malformed-init-ack" && (callErr == nil || !strings.Contains(callErr.Error(), "readiness acknowledgement unavailable")) {
				t.Fatal("owner helper malformed acknowledgement admitted", callErr)
			}

			if mode == "return" && callErr != nil {
				t.Fatal(callErr)
			}
			if mode == "error" && (callErr == nil || !strings.Contains(callErr.Error(), "callback control")) {
				t.Fatal("provider cleanup lost callback error", callErr)
			}
		})
	}
}
func NoDescendantsCleanup(t *testing.T) {
	t.Helper()
	// Registered first: after the fixture/child cleanups, independently prove there
	// is no live or zombie descendant of this test binary in the real native cut.
	t.Cleanup(func() {
		table, err := procidentity.CaptureIndependentTable(context.Background())
		if err != nil {
			t.Error("native cleanup census unavailable", err)
			return
		}
		for _, row := range Descendants(table.Processes, os.Getpid()) {
			t.Errorf("provider cleanup retained descendant pid=%d zombie=%v readError=%v", row.Process.PID, row.Process.Zombie, row.ReadError)
		}
	})
}
func Descendants(rows []procidentity.NativeProcess, parent int) []procidentity.NativeProcess {
	owned := map[int]bool{parent: true}
	for changed := true; changed; {
		changed = false
		for _, row := range rows {
			if owned[row.Process.ParentPID] && !owned[row.Process.PID] {
				owned[row.Process.PID] = true
				changed = true
			}
		}
	}
	var descendants []procidentity.NativeProcess
	for _, row := range rows {
		if row.Process.PID != parent && owned[row.Process.PID] {
			descendants = append(descendants, row)
		}
	}
	return descendants
}
