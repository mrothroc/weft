//go:build unix

package workershutdown

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type capture struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *capture) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	offered := len(p)
	const limit = 128 * 1024
	if len(p) > limit {
		p = p[len(p)-limit:]
	}
	if excess := b.b.Len() + len(p) - limit; excess > 0 {
		b.b.Next(excess)
	}
	_, err := b.b.Write(p)
	return offered, err
}
func (b *capture) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.b.String() }

type foreground struct {
	cmd    *exec.Cmd
	done   <-chan struct{}
	wait   func() error
	stderr *capture
}

func start(t *testing.T, env *e2eutil.LocalWorkerEnv) *foreground {
	t.Helper()
	cmd := exec.Command(e2eutil.HeadBinary(t, "workershutdown.start"), "worker", "start", "--quiet")
	cmd.Dir = env.Root
	cmd.Env = e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_SLEEP_SECS="+env.SleepValue, "WEFT_HOME="+filepath.Join(env.Home, ".weft"), "WEFT_LOG_LEVEL=INFO")
	logs := new(capture)
	cmd.Stdout, cmd.Stderr = logs, logs
	done, wait, err := e2eutil.StartInProcessGroup(cmd)
	if err != nil {
		t.Fatal(err)
	}
	f := &foreground{cmd, done, wait, logs}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logs.String())
		}
		e2eutil.StopProcessGroup(t, cmd, done)
	})
	e2eutil.WorkerConcurrencyWait(t, "worker registration", func() bool {
		var n int
		err := env.DB.QueryRow("SELECT count(*) FROM worker_liveness WHERE project_root = ?", canonicalRoot(t, env.Root)).Scan(&n)
		return err == nil && n == 1
	})
	return f
}
func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil { // #nosec G703 -- Fixture paths are contained in this test's temporary directories.
		t.Fatal(err)
	}
}
func exists(path string) bool { _, err := os.Stat(path); return err == nil }
func interrupt(t *testing.T, f *foreground) {
	t.Helper()
	pid := f.cmd.Process.Pid
	group, err := syscall.Getpgid(pid)
	if err != nil {
		t.Fatal(err)
	}
	if pid <= 1 || group != pid || group == syscall.Getpgrp() {
		t.Fatalf("unsafe foreground group: pid=%d pgid=%d", pid, group)
	}
	if err := syscall.Kill(-group, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
}
func joined(t *testing.T, f *foreground) {
	t.Helper()
	select {
	case <-f.done:
	case <-time.After(e2eutil.WorkerTerminalTimeout):
		t.Fatalf("worker did not exit: %s", f.stderr.String())
	}
	if err := f.wait(); err != nil {
		t.Errorf("worker exit: %v\n%s", err, f.stderr.String())
	}
}
func noPulse(t *testing.T, env *e2eutil.LocalWorkerEnv) {
	t.Helper()
	var n int
	if err := env.DB.QueryRow("SELECT count(*) FROM worker_liveness WHERE project_root = ?", canonicalRoot(t, env.Root)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("worker_liveness retained %d rows after drain", n)
	}
	// An independent provider read must succeed; a dead reader is not absence.
	e2eutil.ToolObject(t, env.MCP.CallTool("projects", map[string]any{"action": "list"}))
}
func installRelay(t *testing.T, env *e2eutil.LocalWorkerEnv) string {
	t.Helper()
	repo := e2eutil.FindRepoRoot()
	source := filepath.Join(repo, "internal/plugin/bundled/staged/weft-local")
	dir := filepath.Join(env.Root, ".weft/plugins/weft-local")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(dir, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	relay := filepath.Join(dir, "relay")
	cmd := exec.Command("go", "build", "-o", relay, "./test/e2e/testdata/worker-stdio-relay")
	cmd.Dir = repo
	cmd.Env = e2eutil.BuildTestEnv(env.Home, env.DBPath, "WEFT_HOME="+filepath.Join(env.Home, ".weft"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build relay: %v: %s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	raw = []byte(strings.Replace(string(raw), "binary: bin/weft-local", "binary: relay", 1))
	write(t, filepath.Join(dir, "plugin.yaml"), raw)
	cfg, err := json.Marshal(map[string]string{"Binary": filepath.Join(dir, "bin/weft-local"), "Barrier": dir})
	if err != nil {
		t.Fatal(err)
	}
	write(t, relay+".json", cfg)
	return dir
}
func pluginChildren(t *testing.T, host int) []execproc.ProcessIdentity {
	t.Helper()
	rows := census(t)
	var children []execproc.ProcessIdentity
	for _, id := range rows {
		if id.ParentPID == host && !id.Zombie {
			children = append(children, id)
		}
	}
	if len(children) == 0 {
		t.Fatal("no live plugin child captured before injection")
	}
	for _, id := range children {
		if id.Birth == "" {
			t.Fatal("missing child birth")
		}
		t.Logf("plugin before injection: %+v", id)
	}
	return children
}
func census(t *testing.T) []execproc.ProcessIdentity {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := (procidentity.ExecutionProbe{}).Census(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
func requireGone(t *testing.T, ids []execproc.ProcessIdentity) {
	t.Helper()
	e2eutil.WorkerConcurrencyWait(t, "captured plugin survived host shutdown", func() bool {
		rows := census(t)
		for _, old := range ids {
			for _, live := range rows {
				if live.PID == old.PID {
					if live.Birth != old.Birth {
						t.Fatalf("identity conflict: %+v => %+v", old, live)
					}
					if !live.Zombie {
						return false
					}
				}
			}
		}
		return true
	})
}

func canonicalRoot(t *testing.T, root string) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func newEnv(t *testing.T) *e2eutil.LocalWorkerEnv {
	t.Helper()
	t.Setenv("WEFT_HOME", filepath.Join(t.TempDir(), ".weft"))
	return e2eutil.NewLocalWorkerEnv(t, 0)
}
