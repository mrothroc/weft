//go:build unix

package weftsdlc

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const guidance = "For the operator. You must not answer these questions. Ask now or finish work first.\n"
const first = `- "R7" [blocking · project "alpha" · run "42"] "Retry?"
`
const more = `- "P2" [project "beta"] "Keep beta?"
- "P3" [project "alpha"] "Ship Friday?"
`
const one = "1 pending decisions, 1 blocking\n" + guidance + first
const all = "3 pending decisions, 1 blocking\n" + guidance + first + more

type stopFixture struct{ home, script, python, bin string }

func stopTest(t *testing.T) stopFixture {
	t.Helper()
	dir := t.TempDir()
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	f := stopFixture{dir, filepath.Join(dir, "hook"), py, filepath.Join(dir, "weft")}
	script, err := PluginFS.ReadFile("hooks/weft-stop.sh")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{f.script: string(script), f.bin: `#!/bin/sh
case "$*" in
"workspace resolve --output json") echo '{"workspace":"team"}';;
"decisions list --view requests --state pending --summary")
 case "$PAGE" in fail) exit 1;; slow) /bin/sleep 30; PAGE=$VALID;; esac
 printf %s "$PAGE";;
*) exit 3;;
esac
`} {
		if err := os.WriteFile(name, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if installed, err := os.ReadFile(f.script); err != nil || !bytes.Equal(installed, script) {
		t.Fatal("ordinary fixture changed the shipped hook")
	}
	return f
}

func (f stopFixture) command(session, page string, active bool) *exec.Cmd {
	data, _ := json.Marshal(map[string]any{"hook_event_name": "Stop", "session_id": session, "cwd": f.home, "stop_hook_active": active})
	cmd := exec.Command("/bin/sh", f.script, f.python, f.bin)
	cmd.Env = []string{"HOME=" + f.home, "PATH=" + f.home + ":/bin", "PAGE=" + page, "VALID=" + one}
	cmd.Stdin = bytes.NewReader(data)
	return cmd
}

func (f stopFixture) run(t *testing.T, session, page string, active bool, want string) {
	t.Helper()
	cmd := f.command(session, page, active)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if want != "" {
		code = 2
	}
	if cmd.ProcessState.ExitCode() != code || stderr.String() != want || out.Len() != 0 {
		t.Fatalf("want exit %d stderr %q, got %v stdout %q stderr %q", code, want, err, out.String(), stderr.String())
	}
}

func TestStopProviderSessions(t *testing.T) {
	f := stopTest(t)
	f.run(t, "a", one, false, one)
	f.run(t, "a", one, false, "")
	f.run(t, "a", all, false, "3 pending decisions, 1 blocking\n"+guidance+"Already shown in this session: 1.\n"+more)
	f.run(t, "b", all, false, all)
	f.run(t, "b", all, false, "")
}

func TestStopWorkspaceSilent(t *testing.T) {
	f := stopTest(t)
	f.run(t, "a", "0 pending decisions, 0 blocking\n"+guidance, false, "")
	f.run(t, "a", "", false, "")
}

func TestStopCommitBeforeOutput(t *testing.T) {
	f := stopTest(t)
	f.run(t, "a", one, true, "")
	data, _ := os.ReadFile(f.script)
	for _, op := range []string{"os.fsync(", "os.replace("} {
		broken := strings.ReplaceAll(string(data), op, "raise OSError(")
		if err := os.WriteFile(f.script, []byte(broken), 0700); err != nil { //nolint:gosec // G703: test-controlled path under t.TempDir()
			t.Fatal(err)
		}
		f.run(t, "a", one, false, "")
	}
	if err := os.WriteFile(f.script, data, 0700); err != nil { //nolint:gosec // G703: test-controlled path under t.TempDir()
		t.Fatal(err)
	}
	cmd := f.command("a", one, false)
	pipe, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err = io.ReadFull(pipe, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(f.home, ".local/state/weft/claude", strings.Repeat("?", 64)))
	if len(files) != 1 {
		t.Fatal("state missing at first byte")
	}
	if b, err := os.ReadFile(files[0]); err != nil || string(b) != `["R7"]` {
		t.Fatal(string(b), err)
	}
	if err = cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 2 {
		t.Fatal(err)
	}
	f.run(t, "a", all, true, "")
	a, b := f.command("race", one, false), f.command("race", one, false)
	for _, c := range []*exec.Cmd{a, b} {
		if err = c.Start(); err != nil {
			t.Fatal(err)
		}
	}
	_ = a.Wait()
	_ = b.Wait()
	if a.ProcessState.ExitCode()+b.ProcessState.ExitCode() != 2 || a.ProcessState.Success() == b.ProcessState.Success() {
		t.Fatal("expected one wake")
	}
}

func TestStopFailureSilent(t *testing.T) {
	f := stopTest(t)
	bad := f.command("a", one, false)
	bad.Stdin = strings.NewReader("{")
	if out, err := bad.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatal(err, string(out))
	}
	for _, p := range []string{"fail", one + first, strings.Replace(one, "operator", "agent", 1)} {
		f.run(t, "a", p, false, "")
	}
	f.run(t, "a", one, false, one)
	t.Run("timeout", func(t *testing.T) {
		slow := stopTest(t)
		script, err := os.ReadFile(slow.script)
		if err != nil {
			t.Fatal(err)
		}
		short := bytes.Replace(script, []byte("TIMEOUT = 4"), []byte("TIMEOUT = 0.18"), 1)
		if bytes.Equal(script, short) {
			t.Fatal("timeout override did not apply")
		}
		if err := os.WriteFile(slow.script, short, 0700); err != nil { //nolint:gosec // G703: test-controlled path under t.TempDir()
			t.Fatal(err)
		}
		slow.run(t, "slow", "slow", false, "")
	})
	f.python = f.home + "/gone"
	f.run(t, "b", all, false, "")
}
