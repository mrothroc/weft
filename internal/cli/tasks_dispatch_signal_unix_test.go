//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type cliSignalEngine struct{ dir string }

type cliSignalSink struct {
	executor.EventSink
	terminals *atomic.Int64
}

func (s cliSignalSink) Deliver(ctx context.Context, event executor.RunEvent) (executor.EventReceipt, error) {
	if event.Kind == "terminal_outcome" {
		s.terminals.Add(1)
	}
	return s.EventSink.Deliver(ctx, event)
}

func (e cliSignalEngine) Execute(ctx context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	if err := cliSignalWrite(e.dir, "workspace", []byte(ws.RootDir)); err != nil {
		return gate.StageOutput{}, err
	}
	if err := os.WriteFile(filepath.Join(ws.RootDir, "dirty-fixture"), []byte("interrupted fixture"), 0600); err != nil {
		return gate.StageOutput{}, err
	}
	r := execproc.Run(ctx, execproc.Spec{Binary: "/bin/sh", Args: []string{"-c", `
printf '%s\n' "$$" > "$WEFT_SS_SIGNAL_DIR/leader"
/bin/sh -c 'printf "%s\n" "$$" > "$WEFT_SS_SIGNAL_DIR/child"; sleep 60 & printf "%s\n" "$!" > "$WEFT_SS_SIGNAL_DIR/grandchild"; wait' &
wait
`}, Dir: ws.RootDir, Timeout: time.Minute, WaitDelay: time.Second})
	return gate.StageOutput{}, r.Err
}

func cliSignalWrite(dir, name string, data []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.Join(err, root.Close())
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close(), root.Close())
}

func TestSingleShotSignalHelper(t *testing.T) {
	dir := os.Getenv("WEFT_SS_SIGNAL_DIR")
	if dir == "" {
		t.Skip("fixture subprocess entry")
	}
	root, _, _, deps, toolDeps := cliWorkflowFixture(t)
	deps.EngineFactory = func(string) (executor.RuntimeEngine, error) { return cliSignalEngine{dir: dir}, nil }
	var terminals atomic.Int64
	deps.WrapSink = func(base executor.EventSink) executor.EventSink {
		return cliSignalSink{EventSink: base, terminals: &terminals}
	}
	installCLIFixtureTool(t, toolDeps)
	tasksDispatchCmd.SetOut(os.Stdout)
	tasksDispatchCmd.SetContext(t.Context())
	tasksDispatchCmd.SetArgs([]string{"--prompt", "fixture interrupted work", "--placement", "adhoc", "--executor", "fixture", "--root", root})
	err := tasksDispatchCmd.Execute()
	if writeErr := cliSignalWrite(dir, "terminal-count", []byte(strconv.FormatInt(terminals.Load(), 10))); writeErr != nil {
		t.Fatal(writeErr)
	}
	if err == nil {
		os.Exit(0)
	}
	exitCommandError(err)
}
