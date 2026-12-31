//go:build unix

package weftsdlc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func askSessionPath(home, session string) string {
	encoded, err := json.Marshal(session)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(encoded)
	return filepath.Join(home, ".weft", "ask", fmt.Sprintf("%x", sum))
}

func writeAskScript(t *testing.T) string {
	t.Helper()
	data, err := PluginFS.ReadFile("hooks/weft-ask.py")
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(t.TempDir(), "weft-ask.py")
	if err := os.WriteFile(script, data, 0700); err != nil {
		t.Fatal(err)
	}
	return script
}

type askLockHolder struct {
	cancel context.CancelFunc
	stdin  io.WriteCloser
	done   chan struct{}
	once   sync.Once
}

func holdAskLock(t *testing.T, python, lockPath string) *askLockHolder {
	t.Helper()
	const code = `import fcntl,sys
f=open(sys.argv[1],"a")
fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
print("locked", flush=True)
sys.stdin.readline()
`
	ctx, cancel := context.WithCancel(t.Context())
	cmd := exec.CommandContext(ctx, python, "-I", "-c", code, lockPath)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "locked" {
		cancel()
		_ = cmd.Wait()
		t.Fatalf("lock helper did not take lock: line=%q err=%v stderr=%q", line, err, stderr.String())
	}
	h := &askLockHolder{cancel: cancel, stdin: stdin, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(h.done)
	}()
	t.Cleanup(func() { h.release(t) })
	return h
}

func (h *askLockHolder) release(t *testing.T) {
	t.Helper()
	h.once.Do(func() {
		_ = h.stdin.Close()
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			h.cancel()
			select {
			case <-h.done:
			case <-time.After(time.Second):
				t.Error("lock helper did not exit")
			}
		}
	})
}

func TestAskRecordLockContention(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("manual", func(t *testing.T) {
		home := t.TempDir()
		script := writeAskScript(t)
		root := filepath.Join(home, ".weft", "ask")
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		session := "manual"
		recordPath := askSessionPath(home, session)
		holder := holdAskLock(t, python, recordPath+".lock")

		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		cmd := exec.CommandContext(ctx, python, "-I", script, "check", "alpha")
		cmd.Dir = home
		cmd.Env = []string{
			"HOME=" + home,
			"PATH=" + os.Getenv("PATH"),
			"CLAUDE_CODE_SESSION_ID=" + session,
		}
		var out bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan struct{})
		var runErr error
		go func() {
			runErr = cmd.Wait()
			close(done)
		}()
		t.Cleanup(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("manual command did not exit")
			}
		})

		select {
		case <-done:
			t.Fatalf("manual command did not wait for held record lock: err=%v output=%q", runErr, out.String())
		case <-time.After(400 * time.Millisecond):
		}
		holder.release(t)
		select {
		case <-done:
			if runErr != nil {
				t.Fatalf("manual command failed after lock release: err=%v output=%q", runErr, out.String())
			}
			if !strings.Contains(out.String(), "0 pending decisions, 0 blocking") {
				t.Fatalf("unexpected manual output: %q", out.String())
			}
		case <-time.After(10 * time.Second):
			t.Fatal("manual command did not finish after lock release")
		}
	})

	t.Run("watcher", func(t *testing.T) {
		home := t.TempDir()
		script := writeAskScript(t)
		root := filepath.Join(home, ".weft", "ask")
		if err := os.MkdirAll(root, 0700); err != nil {
			t.Fatal(err)
		}
		session := "watch"
		recordPath := askSessionPath(home, session)
		record := `{"alpha":{"req-1":{"owner":["weft-local","bundled"],"cwd":` +
			mustJSON(t, home) + `,"db":null}}}`
		if err := os.WriteFile(recordPath, []byte(record), 0600); err != nil {
			t.Fatal(err)
		}

		bin := filepath.Join(home, "bin")
		if err := os.MkdirAll(bin, 0700); err != nil {
			t.Fatal(err)
		}
		calls := filepath.Join(home, "calls")
		fake := `#!/bin/sh
echo "$*" >> "$ASK_CALLS"
printf '%s\n' '{"contract_version":1,"_meta":{"serving_plugin":{"id":"weft-local","origin":"bundled"}},"request":{"contract_version":1,"subject_kind":"project","project_id":"alpha","request_id":"req-1","state":"pending"}}'
`
		if err := os.WriteFile(filepath.Join(bin, "weft"), []byte(fake), 0700); err != nil {
			t.Fatal(err)
		}

		holder := holdAskLock(t, python, recordPath+".lock")

		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		cmd := exec.CommandContext(ctx, python, "-I", script, "check", "--stop")
		cmd.Dir = home
		cmd.Env = []string{
			"HOME=" + home,
			"PATH=" + bin + ":" + os.Getenv("PATH"),
			"ASK_CALLS=" + calls,
			"WEFT_ASK_TEST=1",
			"WEFT_ASK_TEST_INTERVAL=0.2",
			"WEFT_ASK_TEST_WINDOW=60",
			"CLAUDE_CODE_SESSION_ID=ignored",
		}
		event, err := json.Marshal(map[string]any{
			"session_id":       session,
			"cwd":              home,
			"stop_hook_active": false,
		})
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = bytes.NewReader(event)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		done := make(chan struct{})
		var runErr error
		go func() {
			runErr = cmd.Wait()
			close(done)
		}()
		var stopOnce sync.Once
		stop := func() {
			stopOnce.Do(func() {
				select {
				case <-done:
					return
				default:
				}
				_ = cmd.Process.Signal(syscall.SIGTERM)
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					cancel()
					select {
					case <-done:
					case <-time.After(2 * time.Second):
						t.Error("watcher did not exit")
					}
				}
			})
		}
		t.Cleanup(func() {
			stop()
			cancel()
		})

		select {
		case <-done:
			t.Fatalf("watcher exited under held record lock: err=%v stdout=%q stderr=%q",
				runErr, stdout.String(), stderr.String())
		case <-time.After(400 * time.Millisecond):
		}
		holder.release(t)

		deadline := time.Now().Add(10 * time.Second)
		for {
			data, err := os.ReadFile(calls)
			if err == nil && len(bytes.TrimSpace(data)) > 0 {
				if !strings.Contains(string(data), "decisions await") {
					t.Fatalf("unexpected watcher call: %q", string(data))
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("watcher did not read after lock release")
			}
			select {
			case <-done:
				t.Fatalf("watcher exited before reading after lock release: err=%v stdout=%q stderr=%q",
					runErr, stdout.String(), stderr.String())
			case <-time.After(20 * time.Millisecond):
			}
		}
		time.Sleep(100 * time.Millisecond)
		select {
		case <-done:
			t.Fatalf("watcher exited after reading: err=%v stdout=%q stderr=%q",
				runErr, stdout.String(), stderr.String())
		default:
		}
	})
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
