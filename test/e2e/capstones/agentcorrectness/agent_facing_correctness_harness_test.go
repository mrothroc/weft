package agentcorrectness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/bundledcache"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type acFixture struct {
	binary, root, home, db, cache, version string
	env                                    []string
	ctx                                    context.Context
}

func acNewFixture(t *testing.T, binary string, ctx context.Context) acFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := acFixture{binary: binary, root: filepath.Join(base, "project"), home: filepath.Join(base, "home"), cache: filepath.Join(base, "cache"), ctx: ctx}
	f.db = filepath.Join(f.root, ".weft", "sdlc.db")
	vars := map[string]string{"PATH": os.Getenv("PATH"), "HOME": f.home, "WEFT_HOME": filepath.Join(base, "weft-home"), "WEFT_PROJECT_ROOT": f.root, "WEFT_NO_KEYCHAIN": "1", "WEFT_MCP_DISABLE_STALENESS_CHECK": "1", "GOTOOLCHAIN": "auto", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull, "WEFT_RUNTIME_DIR": filepath.Join(base, "runtime"), "WEFT_BUNDLED_PLUGIN_CACHE": f.cache}
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "TMPDIR"} {
		vars[key] = filepath.Join(base, key)
	}
	for _, dir := range []string{f.root, f.home, f.cache, vars["WEFT_HOME"], vars["WEFT_RUNTIME_DIR"], vars["XDG_CONFIG_HOME"], vars["XDG_CACHE_HOME"], vars["XDG_DATA_HOME"], vars["XDG_STATE_HOME"], vars["TMPDIR"]} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	runtimeInfo, err := os.Stat(vars["WEFT_RUNTIME_DIR"])
	if err != nil || runtimeInfo.Mode().Perm() != 0700 {
		t.Fatalf("AC9 private runtime mode: %v %v", runtimeInfo, err)
	}
	// Allowlisted environment: real HOME, ~/.weft, ~/.claude and cloud credentials never enter a launch.
	for key, value := range vars {
		f.env = append(f.env, key+"="+value)
	}
	// Keep the desktop notifier off the real PATH even on failure/completion paths.
	shims := filepath.Join(base, "shims")
	if err := os.Mkdir(shims, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"osascript", "notify-send", "terminal-notifier"} {
		if err := os.WriteFile(filepath.Join(shims, name), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	f.env = acSetEnv(f.env, "PATH", shims+string(os.PathListSeparator)+vars["PATH"])
	f.cli(t, "init")
	if _, err := os.Stat(filepath.Join(f.root, ".weft", "config.json")); err != nil {
		t.Fatalf("own project initialization: %v", err)
	}
	return f
}

type acProcess struct {
	finishOnce sync.Once
	cmd        *exec.Cmd
	stdin      io.WriteCloser
	stdout     io.ReadCloser
	exited     <-chan struct{}
	wait       func() error
	tree       *e2eutil.OwnedProcessTree
	once       sync.Once
	stopErr    error
	stderr     bytes.Buffer
}

func (f acFixture) launch(t *testing.T, args ...string) *acProcess {
	t.Helper()
	// The shell barrier permits identity capture before even a short CLI can exit.
	argv := append([]string{"-c", `read -r launch || exit 1; exec "$@"`, "ac-owned", f.binary, "--db", f.db}, args...)
	p := &acProcess{cmd: exec.Command("/bin/sh", argv...)} // #nosec G702 -- attributed test binary; arguments are separate argv entries.
	p.cmd.Dir = f.root
	p.cmd.Env = f.env
	p.cmd.Stderr = &p.stderr
	var err error
	p.stdin, err = p.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	p.stdout = readPipe
	p.cmd.Stdout = writePipe
	// Unlike StdoutPipe, this read end is not closed by cmd.Wait before it drains.
	defer func() { _ = writePipe.Close() }()
	t.Cleanup(func() { p.finish(t) }) // Registered before Start, including initial observation failure.
	p.exited, p.wait, err = e2eutil.StartInProcessGroup(p.cmd)
	if err != nil {
		t.Fatal(err)
	}
	_ = writePipe.Close()
	p.tree = e2eutil.ObserveOwnedProcessTree(t, p.cmd.Process.Pid, true)
	return p
}

func acStopOwnedProcess(t *testing.T, p *acProcess, ctx context.Context) error {
	t.Helper()
	p.once.Do(func() {
		if p.exited == nil {
			_ = p.stdin.Close()
			_ = p.stdout.Close()
			return
		}
		select {
		case <-p.exited:
			// Short CLI calls were observed through natural exit. The independent
			// WaitStopped in finish still proves the retained descendants are gone.
			_ = p.stdin.Close()
			p.stopErr = p.wait()
			_ = p.stdout.Close()
			return
		default:
		}
		operation := func() error {
			_ = p.stdin.Close()
			select {
			case <-p.exited:
				return p.wait()
			case <-ctx.Done():
				e2eutil.StopProcessGroup(t, p.cmd, p.exited)
			case <-time.After(5 * time.Second):
				e2eutil.StopProcessGroup(t, p.cmd, p.exited)
			}
			return nil
		}
		if p.tree != nil {
			p.stopErr = p.tree.CleanupThrough(ctx, operation)
		} else {
			e2eutil.StopProcessGroup(t, p.cmd, p.exited)
		}
		_ = p.stdout.Close()
	})
	return p.stopErr
}

func (p *acProcess) finish(t *testing.T) {
	t.Helper()
	p.finishOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		err := acStopOwnedProcess(t, p, ctx)
		// Independent barrier: a broken stopper cannot certify its own success.
		if p.tree != nil {
			err = errors.Join(err, p.tree.WaitStopped(ctx))
		}
		if err != nil {
			t.Errorf("AC9 leftover owned process tree after %s: %v", t.Name(), err)
			if p.tree != nil {
				_ = p.tree.KillOwned()
			}
			if p.exited != nil {
				e2eutil.StopProcessGroup(t, p.cmd, p.exited)
			}
			_ = p.stdin.Close()
			_ = p.stdout.Close()
		}
	})
}

func (f acFixture) cli(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, 30*time.Second)
	defer cancel()
	p := f.launch(t, args...)
	var out bytes.Buffer
	readDone := make(chan error, 1)
	go func() { _, err := io.Copy(&out, p.stdout); readDone <- err }()
	err := p.tree.ObserveThrough(ctx, func() error {
		if _, err := fmt.Fprintln(p.stdin, "run"); err != nil {
			return err
		}
		_ = p.stdin.Close()
		select {
		case <-p.exited:
			return p.wait()
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		p.finish(t)
	}
	var readErr error
	select {
	case readErr = <-readDone:
	case <-ctx.Done():
		err = errors.Join(err, ctx.Err())
		p.finish(t) // Closing our read end unblocks the drain on failure/timeout.
		readErr = <-readDone
	}
	// Drain before closing stdout: even an owned pipe can lose buffered output
	// when teardown closes it ahead of the reader.
	p.finish(t)
	if err != nil || readErr != nil {
		t.Fatalf("CLI %v: %v / %v stdout=%s stderr=%s", args, err, readErr, out.String(), p.stderr.String())
	}
	return out.String()
}

type acReply struct {
	wire e2eutil.JSONRPCResponse
	err  error
}
type acMCP struct {
	process             *acProcess
	fixture             acFixture
	replies             chan acReply
	readerDone          chan struct{}
	next                int
	successes, failures int
}

func acStartMCP(t *testing.T, f acFixture) *acMCP {
	t.Helper()
	p := f.launch(t, "mcp")
	m := &acMCP{process: p, fixture: f, replies: make(chan acReply, 1), readerDone: make(chan struct{}), next: 1}
	t.Cleanup(func() { p.finish(t); <-m.readerDone })
	go func() {
		defer close(m.readerDone)
		scanner := bufio.NewScanner(p.stdout)
		scanner.Buffer(make([]byte, 4096), 4<<20)
		for scanner.Scan() {
			var r e2eutil.JSONRPCResponse
			err := json.Unmarshal(scanner.Bytes(), &r)
			if r.ID == 0 && err == nil {
				continue
			}
			select {
			case m.replies <- acReply{r, err}:
			case <-p.exited:
				return
			}
		}
		select {
		case m.replies <- acReply{err: errors.Join(io.EOF, scanner.Err())}:
		case <-p.exited:
		}
	}()
	if _, err := fmt.Fprintln(p.stdin, "run"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 20*time.Second)
	defer cancel()
	raw := m.host(t, ctx, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "agent-facing-capstone", "version": "1"}})
	var init struct {
		ProtocolVersion string         `json:"protocolVersion"`
		ServerInfo      map[string]any `json:"serverInfo"`
	}
	acDecode(t, raw, &init)
	if init.ProtocolVersion != "2024-11-05" || init.ServerInfo["name"] == nil {
		t.Fatalf("initialize shape: %s", raw)
	}
	if _, err := fmt.Fprintln(p.stdin, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *acMCP) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	id := m.next
	m.next++
	data, err := json.Marshal(e2eutil.JSONRPCRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintln(m.process.stdin, string(data)); err != nil {
		return nil, err
	}
	select {
	case r := <-m.replies:
		if r.err != nil {
			return nil, r.err
		}
		if r.wire.ID != id || len(r.wire.Error) != 0 {
			return nil, fmt.Errorf("JSON-RPC response: %+v", r.wire)
		}
		return r.wire.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// initialize and tools/list are host-served and excluded from serving identity.
// Every plugin-routed tools/call, including setup and readback, uses agentCall.
func (m *acMCP) host(t *testing.T, ctx context.Context, method string, args any) json.RawMessage {
	t.Helper()
	if method != "initialize" && method != "tools/list" {
		t.Fatalf("unchecked routed method %s", method)
	}
	raw, err := m.request(ctx, method, args)
	if err != nil {
		m.process.finish(t)
		t.Fatalf("host protocol %s: %v", method, err)
	}
	return raw
}

func (m *acMCP) capturePlugin(t *testing.T) {
	t.Helper()
	m.process.tree.Refresh(t)
	paths, err := filepath.Glob(filepath.Join(bundledcache.OverrideRoot(m.fixture.cache), "weft-local", "*", "bin", "weft-local"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("known plugin artifact: %v %v", paths, err)
	}
	if err := m.process.tree.RequireChildren(paths[0], 0); err != nil {
		t.Fatal(err)
	}
}

func acDecode(t *testing.T, data []byte, dst any) {
	t.Helper()
	if err := json.Unmarshal(data, dst); err != nil {
		t.Fatalf("wire decode: %v: %s", err, data)
	}
}

func acSetEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, item := range env {
		if !strings.HasPrefix(item, key+"=") {
			out = append(out, item)
		}
	}
	return append(out, key+"="+value)
}
