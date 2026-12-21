package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func installStopFixture(t *testing.T) (string, func(...string) string) {
	t.Helper()
	buf, home, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_RUNTIME_DIR", "")
	t.Setenv("TEST_STOP_CALLS", filepath.Join(home, "calls"))
	t.Chdir(t.TempDir())
	if err := exec.Command("git", "init", "-q").Run(); err != nil {
		t.Fatal(err)
	}
	return home, func(args ...string) string {
		t.Helper()
		buf.Reset()
		if err := execCmd(t, append([]string{args[0], "--client", "claude-code"}, args[1:]...)...); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
}

func TestInstallUnbound(t *testing.T) {
	home, run := installStopFixture(t)
	out := run("install")
	for _, s := range []string{"Reminders will not work here", `weft workspace create "$name"`, `weft workspace assign "$name" "$project_id"`, `weft workspace bind "$name"`} {
		if !strings.Contains(out, s) {
			t.Fatalf("missing %s", s)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "calls")); !os.IsNotExist(err) {
		t.Fatal("unbound lookup")
	}
	if err := workspaceBindCmd.RunE(workspaceBindCmd, []string{"team"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(run("install"), "team: 1 pending") {
		t.Fatal("no count after repair")
	}
}

func TestInstallWorkspace(t *testing.T) {
	home, run := installStopFixture(t)
	linked := filepath.Join(t.TempDir(), "linked")
	for _, args := range [][]string{{"-c", "user.name=Test", "-c", "user.email=test@example.org", "commit", "--allow-empty", "-qm", "initial"}, {"worktree", "add", "--detach", linked}} {
		if b, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatal(err, string(b))
		}
	}
	if err := workspaceBindCmd.RunE(workspaceBindCmd, []string{"team"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(run("install", "--install-db", filepath.Join(home, "store")), "team: 1 pending") {
		t.Fatal("missing workspace/count")
	}
	settings, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	var v struct {
		Hooks struct {
			Stop []struct {
				Hooks []struct {
					Command string
					Args    []string
				}
			}
		}
	}
	if err := json.Unmarshal(settings, &v); err != nil {
		t.Fatal(err)
	}
	hook := v.Hooks.Stop[0].Hooks[0]
	if !filepath.IsAbs(hook.Args[1]) {
		t.Fatal(hook.Args)
	}
	cmd := exec.Command(hook.Command, hook.Args...)
	cmd.Env = append(os.Environ(), "PATH=/usr/bin:/bin")
	cmd.Stdin = strings.NewReader(`{"session_id":"abc","stop_hook_active":false,"hook_event_name":"Stop","cwd":"` + linked + `"}`)
	out, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), "Retry?") {
		t.Fatal(err, string(out))
	}
	b, _ := os.ReadFile(filepath.Join(home, "calls"))
	if strings.Count(string(b), "--db "+filepath.Join(home, "store")) != 2 {
		t.Fatalf("lookup calls %s", b)
	}
}

func TestInstallStopRoundTrip(t *testing.T) {
	for _, scope := range []string{"user", "project"} {
		t.Run(scope, func(t *testing.T) {
			home, run := installStopFixture(t)
			if scope == "project" {
				home = projectRoot()
			}
			root := filepath.Join(home, ".claude")
			if err := os.MkdirAll(root, 0700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, "settings.json")
			if scope == "project" {
				file = filepath.Join(root, "settings.local.json")
			}
			const original = `{"theme":"dark","hooks":{"Stop":[{"hooks":[{"type":"command","command":"keep"}]}]}}`
			if err := os.WriteFile(file, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			read := func() string {
				b, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			run("install", "--scope", scope, "--dry-run")
			if read() != original {
				t.Fatal("dry-run wrote settings")
			}
			run("install", "--scope", scope)
			if strings.Count(read(), "asyncRewake") != 1 {
				t.Fatal("missing Stop group", read())
			}
			if scope == "project" {
				dst := filepath.Join(root, "settings.json")
				if err := os.Rename(file, dst); err != nil {
					t.Fatal(err)
				}
				file = dst
			}
			report := run("install", "--scope", scope, "--install-db", filepath.Join(home, "changed.db"))
			if !strings.Contains(report, "--install-db") || !strings.Contains(report, "--scope "+scope) {
				t.Fatal("repair drops scope or store")
			}
			if !strings.Contains(read(), "changed.db") {
				t.Fatal("stale Stop arguments after reinstall")
			}
			saved := read()
			edited := strings.Replace(saved, "changed.db", "other.db", 1)
			if err := os.WriteFile(file, []byte(edited), 0600); err != nil {
				t.Fatal(err)
			}
			command := filepath.Join(root, "commands", "plan.md")
			if err := os.Remove(command); err != nil {
				t.Fatal(err)
			}
			report = run("install", "--scope", scope)
			if !strings.Contains(report, "Reminders will not work here") || read() != edited {
				t.Fatal("modified group not preserved and reported")
			}
			if _, err := os.Stat(command); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte(saved), 0600); err != nil {
				t.Fatal(err)
			}
			if strings.Count(read(), "asyncRewake") != 1 || !strings.Contains(read(), "keep") {
				t.Fatal(read())
			}
			run("uninstall", "--scope", scope)
			if strings.Contains(read(), "asyncRewake") || !strings.Contains(read(), "keep") || !strings.Contains(read(), "dark") {
				t.Fatal(read())
			}
			if _, err := os.Stat(filepath.Join(root, "hooks", "weft-stop.sh")); !os.IsNotExist(err) {
				t.Fatal("script left behind")
			}
		})
	}
}

// The installed command in these tests is the test executable itself.
func stopFixtureInvocation(args []string) bool {
	raw := strings.Join(args, " ")
	if len(args) >= 2 && args[0] == "--db" {
		args = args[2:]
	}
	calls := os.Getenv("TEST_STOP_CALLS")
	switch strings.Join(args, " ") {
	case "workspace resolve --output json":
		if calls != "" {
			if err := workspaceResolveCmd.Flags().Set("output", "json"); err != nil {
				panic(err)
			}
			if err := workspaceResolveCmd.RunE(workspaceResolveCmd, nil); err != nil {
				panic(err)
			}
		}
		return true
	case "decisions list --view requests --state pending --summary":
		if calls == "" {
			return true
		}
		file, err := os.OpenFile(calls, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600) //nolint:gosec // G703: test-controlled path under t.TempDir()
		if err != nil {
			panic(err)
		}
		_, _ = fmt.Fprintln(file, raw)
		_ = file.Close()
		fmt.Print(`1 pending decisions, 1 blocking
For the operator. You must not answer these questions. Ask now or finish work first.
- "R7" [blocking · project "alpha" · run "42"] "Retry?"
`)
		return true
	}
	return false
}

func TestInstallWithoutPython(t *testing.T) {
	home, run := installStopFixture(t)
	root := filepath.Join(home, ".claude")
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	check := func() {
		t.Helper()
		out := run("install")
		if !strings.Contains(out, "Reminders will not work here") || !strings.Contains(out, "Python 3.8+") {
			t.Fatal("missing Python remedy")
		}
		for _, name := range []string{"commands/plan.md", "skills/doc-currency/SKILL.md"} {
			if _, err := os.Stat(filepath.Join(root, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	check()
	script := filepath.Join(root, "hooks/weft-stop.sh")
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatal("installed hook without Python")
	}
	t.Setenv("PATH", path)
	run("install")
	t.Setenv("PATH", t.TempDir())
	check()
	if _, err := os.Stat(script); err != nil {
		t.Fatal(err)
	}
	run("uninstall")
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Fatal("lost ownership of existing hook")
	}
}

func TestInstallStopConflict(t *testing.T) {
	home, run := installStopFixture(t)
	root := filepath.Join(home, ".claude")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "settings.json")
	for _, raw := range []string{"{", fmt.Sprintf(`{"hooks":{"Stop":[{"hooks":[{"args":[%q]}]}]}}`, filepath.Join(root, "hooks/weft-stop.sh"))} {
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		out := run("install")
		if !strings.Contains(out, "Reminders will not work here") {
			t.Fatal("missing warning")
		}
		if b, err := os.ReadFile(file); err != nil || string(b) != raw {
			t.Fatal("settings changed")
		}
		if err := os.Remove(filepath.Join(root, "commands/plan.md")); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, "hooks/weft-stop.sh")); !os.IsNotExist(err) {
			t.Fatal("unexpected script")
		}
	}
}

func TestInstallStopLeftoverLock(t *testing.T) {
	home, run := installStopFixture(t)
	root := filepath.Join(home, ".claude")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(root, ".weft-stop.lock")
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(lock)
	if err != nil {
		t.Fatal(err)
	}
	run("install")
	if b, err := os.ReadFile(filepath.Join(root, "settings.json")); err != nil || !strings.Contains(string(b), "asyncRewake") {
		t.Fatal("leftover lock blocked hook")
	}
	run("uninstall")
	if after, err := os.Stat(lock); err != nil || !os.SameFile(before, after) {
		t.Fatal("lock file replaced")
	}
}

func TestInstallStopSettings(t *testing.T) {
	home, run := installStopFixture(t)
	root := filepath.Join(home, ".claude")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "settings.json")
	target := filepath.Join(home, "dotfile")
	if err := os.WriteFile(target, []byte(`{"theme":"dark"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../dotfile", file); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"install", "uninstall"} {
		before, err := os.Stat(target)
		if err != nil {
			t.Fatal(err)
		}
		run(action)
		if _, err := os.Readlink(file); err != nil {
			t.Fatal("replaced settings symlink")
		}
		after, err := os.Stat(target)
		if err != nil || after.Mode().Perm() != 0640 || os.SameFile(before, after) {
			t.Fatal("expected atomic replacement retaining 0640")
		}
		b, err := os.ReadFile(target)
		if err != nil || !strings.Contains(string(b), "dark") || strings.Contains(string(b), "asyncRewake") != (action == "install") {
			t.Fatal(string(b), err)
		}
	}
}
