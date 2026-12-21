//go:build darwin

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

type detachedFixtureEngine struct {
	*cliFixtureEngine
	start func() error
}

func (e detachedFixtureEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	out, err := e.cliFixtureEngine.Execute(ctx, lease, ws)
	if err == nil && e.calls == 1 {
		err = e.start()
	}
	return out, err
}

func TestAdhocDetachedLeftoverWarning(t *testing.T) {
	root, engine, _, a, deps := cliWorkflowFixture(t)
	input, stop, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = input.Close() }()
	reply, output, err := os.Pipe()
	if err != nil {
		_ = stop.Close()
		t.Fatal(err)
	}
	defer func() { _ = reply.Close() }()

	var pid int
	var birth time.Time
	defer func() {
		_ = stop.Close()
		_ = output.Close()
		if pid > 1 {
			_ = reply.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := reply.Read(make([]byte, 1)); err != io.EOF {
				t.Errorf("helper did not close its pipe: %v", err)
			}
		}
	}()
	// A sibling of the first engine becomes an orphan between stages.
	// Only this test owns the write end that keeps it alive.
	start := func() error {
		cmd := exec.Command("/bin/sh", "-c", `/bin/cat -u <&3 >&4 2>/dev/null & echo $!`)
		cmd.Dir = root
		cmd.ExtraFiles = []*os.File{input, output}
		data, err := cmd.Output()
		if err != nil {
			return err
		}
		_ = input.Close()
		_ = output.Close()
		pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil {
			return err
		}
		if err := reply.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		if _, err := stop.WriteString("x"); err != nil {
			return err
		}
		if _, err := io.ReadFull(reply, make([]byte, 1)); err != nil {
			return err
		}
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil {
			return err
		}
		if kp.Eproc.Ppid != 1 {
			return fmt.Errorf("helper parent %d", kp.Eproc.Ppid)
		}
		birth = time.Unix(kp.Proc.P_starttime.Sec, int64(kp.Proc.P_starttime.Usec)*1000).UTC()
		return nil
	}
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return detachedFixtureEngine{engine, start}, nil }
	service := mcp.NewDaemonToolWithDeps(nil, deps).ForegroundDispatchService(nil)
	result, err := service.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Root: root, Prompt: "fixture work", Executor: "fixture", Model: "fixture-model"}})
	if err != nil {
		t.Fatal(err)
	}
	var text, raw bytes.Buffer
	if err := renderDispatchOutcome(&text, result, nil); err != nil {
		t.Fatal(err)
	}
	if err := renderDispatchJSON(&raw, result, nil); err != nil {
		t.Fatal(err)
	}
	check := fmt.Sprintf("/bin/ps -p %d -o pid,ppid,lstart,comm", pid)
	var view struct {
		Outcome string `json:"outcome"`
		Warning struct {
			Message   string
			Processes []struct {
				PID        int
				Started    time.Time `json:"started_at"`
				Executable string
				Command    string `json:"check_command"`
			}
		} `json:"detached_process_warning"`
	}
	if err := json.Unmarshal(raw.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Outcome != "completed" || !strings.Contains(text.String(), "outcome=completed exit_code=0") {
		t.Fatal(text.String())
	}
	found := false
	for _, p := range view.Warning.Processes {
		if p.PID == pid && p.Started.Equal(birth) && p.Executable == "cat" && p.Command == check {
			found = true
		}
	}
	line := fmt.Sprintf("WARNING pid=%d started_at=%s executable=%q %s Check with %s", pid, birth.Format(time.RFC3339Nano), "cat", view.Warning.Message, check)
	if !found || !strings.Contains(view.Warning.Message, "another agent") || !strings.Contains(text.String(), line) {
		t.Errorf("missing detached helper %d: %s %s", pid, text.String(), raw.String())
	}
	_ = reply.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := stop.WriteString("y"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(reply, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchDetachedFailedSnapshotOutput(t *testing.T) {
	const msg = "Detached process check could not run."
	for _, kind := range []executor.TerminalReportKind{executor.TerminalReportComplete, executor.TerminalReportFail} {
		out := dispatch.DispatchOutcome{Placement: "adhoc", Observation: &worker.RunObservation{Terminal: executor.TerminalReceipt{Kind: kind, Attempted: true, Confirmed: true}}, Result: &dispatch.ResultReference{RepositoryLocator: "repo", RefName: "branch", BaseCommit: "base", HeadCommit: "head"}}
		status, code := dispatch.ClassifyOutcome(out, nil)
		out.DetachedWarning = &dispatch.DetachedWarning{Message: msg}
		for _, format := range []string{"text", "json"} {
			var buf bytes.Buffer
			err := renderDispatchAs(format, &buf, out, nil)
			var exit *DispatchExitError
			if (code == 0 && err != nil) || (code != 0 && (!errors.As(err, &exit) || exit.Code != code || exit.Outcome != status)) {
				t.Fatalf("exit changed: %v", err)
			}
			if format == "json" {
				var got struct {
					Warning *dispatch.DetachedWarning `json:"detached_process_warning"`
					Outcome string                    `json:"outcome"`
					Code    int                       `json:"exit_code"`
				}
				if json.Unmarshal(buf.Bytes(), &got) != nil || got.Warning == nil || got.Warning.Message != msg || got.Outcome != status || got.Code != code {
					t.Errorf("unexpected JSON: %s", buf.String())
				}
			} else if !strings.Contains(buf.String(), "WARNING "+msg) || !strings.Contains(buf.String(), fmt.Sprintf("outcome=%s exit_code=%d", status, code)) {
				t.Errorf("missing warning or outcome: %s", buf.String())
			}
		}
	}
}
