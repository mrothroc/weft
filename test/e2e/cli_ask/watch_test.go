//go:build unix

package cli_ask

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type watcher struct {
	cmd            *exec.Cmd
	stdout, stderr bytes.Buffer
	done           chan struct{}
	log            string
}

func startWatch(t *testing.T, s *session, interval, window string, active bool, fault string, overrides ...string) *watcher {
	t.Helper()
	dir := t.TempDir()
	w := &watcher{done: make(chan struct{}), log: filepath.Join(dir, "calls")}
	// Signal only after the real provider has taken its snapshot.
	shim := `#!/bin/sh
if [ "$FAULT" = slow ]; then exec sleep 6; fi
if [ "$FAULT" = malformed ]; then
 echo invalid
 echo diagnostic >&2
else
 "$REAL" "$@" || exit 1
fi
echo "$*" >> "$CALLS"
`
	if err := os.WriteFile(filepath.Join(dir, "weft"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	args := []string{"-I"}
	if fault == "orphan" {
		// Simulate reparenting after the first lookup without leaking an orphan.
		args = append(args, "-c", `import os,runpy,sys
parent=os.getppid()
os.getppid=lambda: 1 if os.path.exists(os.environ["CALLS"]) else parent
sys.argv=sys.argv[1:]
runpy.run_path(sys.argv[0],run_name="__main__")`)
	}
	script := filepath.Join(e2eutil.FindRepoRoot(), "plugins/weft-sdlc/hooks/weft-ask.py")
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	// Exercise the direct argv registration from a private installed copy.
	installed := filepath.Join(dir, "installed helper.py")
	body, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(installed, body, 0700); err != nil { // #nosec G703 -- test-owned temporary directory.
		t.Fatal(err)
	}
	w.cmd = exec.CommandContext(ctx, installed, "check", "--stop")
	if fault == "orphan" {
		w.cmd = exec.CommandContext(ctx, "python3", append(args, installed, "check", "--stop")...)
	}
	w.cmd.Dir = dir
	w.cmd.Env = e2eutil.BuildTestEnv(s.home, e2eutil.TestDB(t), "PATH="+dir+":"+os.Getenv("PATH"),
		"REAL="+e2eutil.HeadBinary(t, "watch"), "CALLS="+w.log, "FAULT="+fault,
		"CLAUDE_CODE_SESSION_ID=not-the-hook-session", "WEFT_ASK_TEST=1",
		"WEFT_ASK_TEST_INTERVAL="+interval, "WEFT_ASK_TEST_WINDOW="+window)
	w.cmd.Env = append(w.cmd.Env, overrides...)
	event, err := json.Marshal(map[string]any{"session_id": s.id, "cwd": dir, "stop_hook_active": active})
	if err != nil {
		t.Fatal(err)
	}
	w.cmd.Stdin = bytes.NewReader(event)
	w.cmd.Stdout = &w.stdout
	w.cmd.Stderr = &w.stderr
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = w.cmd.Wait(); close(w.done) }()
	t.Cleanup(func() { cancel(); <-w.done })
	return w
}

func (w *watcher) calls(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(w.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return bytes.Count(data, []byte("\n"))
}

func (w *watcher) firstRead(t *testing.T) {
	t.Helper()
	for w.calls(t) == 0 {
		select {
		case <-w.done:
			t.Fatalf("no first read: %s", w.stderr.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (w *watcher) expect(t *testing.T, code int, want ...string) {
	t.Helper()
	<-w.done
	msg := w.stderr.String()
	if w.cmd.ProcessState.ExitCode() != code || w.stdout.Len() != 0 || (code == 0 && msg != "") {
		t.Fatalf("want exit %d, got %v stdout=%q stderr=%q", code, w.cmd.ProcessState, w.stdout.String(), msg)
	}
	containsAll(t, msg, want...)
}

func (s *session) answer(id string) {
	s.cli("decisions", "answer", "--request-id", id, "--option", "choice_2", "--note", "Monday", "--decided-by", "human")
}

func TestWatchWakesOnAnswer(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	w := startWatch(t, s, "0.2", "60", false, "")
	w.firstRead(t)
	s.answer(id)
	w.expect(t, 2, id, "Wait?", "choice_2", "No ✓", "Monday")
	startWatch(t, s, "1", "60", true, "").expect(t, 0)
}

func TestWatchWakesOnCancel(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	w := startWatch(t, s, "0.2", "60", false, "")
	w.firstRead(t)
	s.cli("decisions", "cancel", "--request-id", id, "--note", "obsolete")
	w.expect(t, 2, id, "cancelled", "obsolete", "no approval")
	startWatch(t, s, "1", "60", false, "").expect(t, 0)
}

func TestWatchSilentWithoutRequests(t *testing.T) {
	s := scratch(t)
	s.ask()
	s.id = "unrelated"
	w := startWatch(t, s, "1", "60", false, "")
	w.expect(t, 0)
	if w.calls(t) != 0 {
		t.Fatal("looked up another session's request")
	}
}

func TestWatchSingleHolder(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	// The interval exceeds the test deadline. Only a Stop during the wait
	// can get the holder to observe the answer from the active turn.
	holder := startWatch(t, s, "300", "600", false, "")
	holder.firstRead(t)
	s.answer(id)
	next := startWatch(t, s, "300", "600", false, "")
	next.expect(t, 0)
	holder.expect(t, 2, id, "Monday")
	if next.calls(t) != 0 || holder.calls(t) != 2 {
		t.Fatal("expected only the holder to reread")
	}
}

func TestWatchExpiryOnce(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	first := startWatch(t, s, "60", "4", false, "")
	first.firstRead(t)
	if err := first.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	first.expect(t, 0)
	// A fresh 60-second window would outlast the fixture. Keep the original deadline.
	startWatch(t, s, "60", "60", false, "").expect(t, 2, id, "Watch ended", "check", "chat", "record")
	containsAll(t, s.list("requests", 1), id)
	w := startWatch(t, s, "60", "60", true, "")
	w.expect(t, 0)
	if w.calls(t) != 1 {
		t.Fatal("expired request needs exactly one snapshot")
	}
	s.answer(id)
	startWatch(t, s, "60", "60", false, "").expect(t, 2, id, "Monday")
}

func TestWatchStopsWhenParentGone(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	w := startWatch(t, s, "0.2", "60", false, "orphan")
	w.expect(t, 0)
	if w.calls(t) != 1 {
		t.Fatal("expected exactly one lookup before reparenting")
	}
	containsAll(t, s.run(true, "check"), id)
}

func TestWatchFailureSilent(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	w := startWatch(t, s, "1", "60", false, "malformed")
	w.expect(t, 0)
	if w.calls(t) != 1 {
		t.Fatal("expected one failed lookup")
	}
	containsAll(t, s.run(true, "check"), id)
}

func TestWatchActiveTurnDelivery(t *testing.T) {
	s := scratch(t)
	first := s.ask()
	s.answer(first)
	s.pid = e2eutil.ExtractID(t, s.cli("projects", "create", "--name", "second"))
	second := s.ask()
	s.answer(second)
	w := startWatch(t, s, "300", "600", true, "")
	w.expect(t, 2, first, second, "Monday")
	if strings.Count(w.stderr.String(), "answered") != 2 {
		t.Fatal("expected both receipts once")
	}
	startWatch(t, s, "300", "600", true, "").expect(t, 0)
}

func TestWatchRearmOnce(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	// The run reserves a quarter of its limit for the last lookup. A real CLI
	// lookup needs more than the 0.25 seconds a one-second limit leaves on a
	// loaded Linux host, and a lookup cut off there ends the run silently.
	w := startWatch(t, s, "60", "60", false, "", "WEFT_ASK_TEST_RUN_LIMIT=8")
	w.expect(t, 2, "1 question is still waiting for the operator", "Nothing needs doing", "Watching continues")
	if strings.Count(w.stderr.String(), "Watching continues") != 1 || strings.Contains(w.stderr.String(), "Watch ended") {
		t.Fatal(w.stderr.String())
	}
	containsAll(t, s.list("requests", 1), id)
	next := startWatch(t, s, "0.2", "60", true, "")
	next.firstRead(t)
	s.answer(id)
	next.expect(t, 2, id, "Monday")
}

func TestWatchRunLimitBoundsLookup(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	w := startWatch(t, s, "60", "60", false, "slow", "WEFT_ASK_TEST_RUN_LIMIT=1")
	select {
	case <-w.done:
		w.expect(t, 0)
	case <-time.After(4 * time.Second):
		t.Fatal("provider lookup outlived run limit")
	}
	containsAll(t, s.run(true, "check"), id)
}

func TestWatchRunLimitSilentWhenNothingLive(t *testing.T) {
	s := scratch(t)
	id := s.ask()
	w := startWatch(t, s, "60", "60", false, "", "WEFT_ASK_TEST_RUN_LIMIT=5")
	w.firstRead(t)
	s.answer(id)
	containsAll(t, s.run(true, "check"), id, "Monday")
	w.expect(t, 0)
}
