//go:build unix

package executor

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type effectCapturePeer struct {
	conn       net.Conn
	reader     *bufio.Reader
	receipt    string
	pid, group int
}

func (p *effectCapturePeer) ask(command string) (string, error) {
	if _, err := fmt.Fprintln(p.conn, command); err != nil {
		return "", err
	}
	line, err := p.reader.ReadString('\n')
	return strings.TrimSpace(line), err
}

type effectCaptureFixtureState struct {
	parent, holder *effectCapturePeer
	death          io.ReadCloser
}

func startEffectCaptureFixture(t *testing.T, cmd *exec.Cmd) *effectCaptureFixtureState {
	t.Helper()
	dir, err := os.MkdirTemp("", "effect-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, "s"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	deadline := time.Now().Add(12 * time.Second)
	if err := listener.(*net.UnixListener).SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	death, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = death.Close(); _ = writer.Close() })
	cmd.ExtraFiles = []*os.File{writer}
	env := cmd.Env
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(env, "EFFECT_CAPTURE_FIXTURE=parent", "EFFECT_CAPTURE_SOCKET="+listener.Addr().String())
	// Start and Wait are performed by the caller so the exact production
	// command attachment and cancellation are also exercised here.
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()
	state := &effectCaptureFixtureState{death: death}
	for range 2 {
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetDeadline(deadline)
		reader := bufio.NewReader(conn)
		line, err := reader.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			t.Fatal(err)
		}
		fields := strings.Fields(line)
		if len(fields) < 4 || (fields[0] != "parent" && fields[0] != "holder") {
			t.Fatalf("fixture identity receipt: %q", line)
		}
		pid, e1 := strconv.Atoi(fields[1])
		group, e2 := strconv.Atoi(fields[2])
		if e1 != nil || e2 != nil || pid <= 1 || group <= 1 {
			t.Fatalf("unsafe fixture identity: %q", line)
		}
		peer := &effectCapturePeer{conn: conn, reader: reader, receipt: strings.TrimSpace(line), pid: pid, group: group}
		if fields[0] == "parent" {
			state.parent = peer
		} else {
			state.holder = peer
		}
		t.Cleanup(func() {
			// This fixture waits for its next controller command after echo;
			// the still-open original channel excludes PID reuse before kill.
			_ = conn.SetDeadline(time.Now().Add(time.Second))
			if receipt, err := peer.ask("echo"); err == nil && receipt == peer.receipt {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
			_ = conn.Close()
		})
	}
	if state.parent.group != state.holder.group {
		t.Fatal("fixture descendant did not inherit its parent's process group")
	}
	for _, peer := range []*effectCapturePeer{state.parent, state.holder} {
		if receipt, err := peer.ask("echo"); err != nil || receipt != peer.receipt {
			t.Fatalf("pre-cancel identity challenge: %q %v", receipt, err)
		}
	}
	return state
}

func effectCommandBuilders() map[string]func(context.Context, string, string) (*exec.Cmd, *effectBuffer, *execproc.Capture) {
	return map[string]func(context.Context, string, string) (*exec.Cmd, *effectBuffer, *execproc.Capture){
		"git": func(ctx context.Context, binary, root string) (*exec.Cmd, *effectBuffer, *execproc.Capture) {
			return effectGitCommand(ctx, binary, root, nil, "fsck", "--full", "--strict")
		},
		"config": effectConfigCommand,
	}
}

func TestEffectObserverCancellationContract(t *testing.T) {
	for name, build := range effectCommandBuilders() {
		t.Run(name, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cmd, _, capture := build(ctx, binary, t.TempDir())
			wantDelay := time.Duration(0)
			if name == "git" {
				wantDelay = time.Second
			}
			if cmd.WaitDelay != wantDelay {
				t.Fatalf("WaitDelay changed: %v", cmd.WaitDelay)
			}
			state := startEffectCaptureFixture(t, cmd)
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			cancel()
			// Only the direct child owns this fd. EOF is corroborated below
			// by a joined signal result and a fresh descendant challenge.
			deathDone := make(chan error, 1)
			go func() { _, err := io.Copy(io.Discard, state.death); deathDone <- err }()
			select {
			case err := <-deathDone:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(12 * time.Second):
				t.Fatal("direct-child death receipt missing")
			}
			receipt, survivalErr := state.holder.ask("echo")
			if survivalErr != nil || receipt != state.holder.receipt {
				// A mutation must fail on actual descendant death, not on
				// constructor shape or a watchdog. Preserve native evidence.
				status, probeErr := exec.Command("ps", "-p", strconv.Itoa(state.holder.pid), "-o", "stat=").Output()
				t.Fatalf("descendant survival challenge failed: receipt=%q err=%v native_status=%q probe=%v", receipt, survivalErr, status, probeErr)
			}
			if capture.Complete() {
				t.Fatal("held stderr manufactured EOF")
			}
			if name == "config" {
				select {
				case err := <-done:
					t.Fatalf("zero-delay join returned with held stderr: %v", err)
				default:
				}
				if receipt, err := state.holder.ask("close"); err != nil || receipt != "closed" {
					t.Fatalf("stderr close receipt: %q %v", receipt, err)
				}
			}
			var runErr error
			select {
			case runErr = <-done:
			case <-time.After(12 * time.Second):
				t.Fatal("command join watchdog")
			}
			var exit *exec.ExitError
			if !errors.As(runErr, &exit) || exit.ExitCode() != -1 {
				t.Fatalf("direct child did not die from cancellation: %v", runErr)
			}
			if capture.Complete() != (name == "config") {
				t.Fatalf("EOF receipt after join: %t", capture.Complete())
			}
			if receipt, err := state.holder.ask("echo"); err != nil || receipt != state.holder.receipt {
				t.Fatalf("EOF was confused with drain: %q %v", receipt, err)
			}
			_, _ = state.holder.ask("exit")
		})
	}
}

func TestEffectObserverCleanCompletion(t *testing.T) {
	for name, build := range effectCommandBuilders() {
		t.Run(name, func(t *testing.T) {
			git := diagnosticGitScript(t, "printf 'clean-causal-marker\\n' >&2\nexit 23\n")
			ctx := WithDiagnosticSanitizer(t.Context(), func(s string) string { return s })
			cmd, _, capture := build(ctx, git, t.TempDir())
			runErr := cmd.Run()
			var facts *GitObservationError
			cause := effectCommandFailure(ctx, cmd, capture, runErr, false)
			if !errors.As(cause, &facts) || !facts.StderrComplete || facts.ExitCode == nil || *facts.ExitCode != 23 || !strings.Contains(facts.Stderr, "clean-causal-marker") {
				t.Fatalf("clean completion: %v", cause)
			}
		})
	}
}

func TestEffectGitInheritedWithholding(t *testing.T) {
	if os.Getenv("EFFECT_INHERITED_ISOLATED") != "1" {
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestEffectGitInheritedWithholding$", "-test.v")
		cmd.Env = append(os.Environ(), "EFFECT_INHERITED_ISOLATED=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("inherited attribution: %v\n%s", err, out)
		}
		return
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithDiagnosticSanitizer(t.Context(), func(original string) string { return original })
	cmd, _, capture := effectGitCommand(ctx, binary, t.TempDir(), nil, "fsck", "--full", "--strict")
	state := startEffectCaptureFixture(t, cmd)
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	_, _ = fmt.Fprintln(state.parent.conn, "exit")
	var runErr error
	select {
	case runErr = <-done:
	case <-time.After(12 * time.Second):
		t.Fatal("inherited command join watchdog")
	}
	if receipt, err := state.holder.ask("echo"); err != nil || receipt != state.holder.receipt {
		t.Fatalf("stderr holder did not survive normal child exit: %q %v", receipt, err)
	}
	var facts *GitObservationError
	cause := effectCommandFailure(ctx, cmd, capture, runErr, false)
	if !errors.As(cause, &facts) || facts.ExitCode == nil || *facts.ExitCode != 23 || facts.Status != "exited" {
		t.Fatalf("inherited exit status changed: %v", cause)
	}
	evidence := ExternalEffectEvidence{Reason: "baseline_unreadable"}
	outer := &ExternalEffectCheckError{Evidence: evidence, Err: cause}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	warnEffectCommandFailures(cause, evidence.Reason)
	slog.SetDefault(previous)
	if cause.Error() != "git observation failed" || outer.Error() != evidence.diagnostic("EXTERNAL_EFFECT_CHECK_UNAVAILABLE") {
		t.Fatal("diagnostic capture changed legacy message")
	}
	for _, text := range []string{facts.Stderr, logs.String(), effectTerminalQuestion("EXTERNAL_EFFECT_CHECK_UNAVAILABLE", evidence, outer)} {
		if strings.Contains(text, "unregistered-causal-prefix") {
			t.Fatalf("INCOMPLETE_CAPTURE_DISCLOSURE: %q", text)
		}
		if !strings.Contains(text, "capture_incomplete") {
			t.Fatalf("inherited capture lost withholding reason: %q", text)
		}
	}
	if facts.StderrComplete || facts.StderrTruncated {
		t.Fatalf("inherited capture receipts: %+v", facts)
	}
	_, _ = state.holder.ask("exit")
}
