//go:build unix

package weftsdlc

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"
)

func decisionHook(t *testing.T, event, fake, project string) string {
	t.Helper()
	raw, err := PluginFS.ReadFile("hooks/hooks.json")
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Type, Command string
				Timeout       int
			}
		}
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	groups := config.Hooks[event]
	if len(groups) != 1 || len(groups[0].Hooks) != 1 {
		t.Fatalf("missing unique %s hook", event)
	}
	hook := groups[0].Hooks[0]
	if hook.Type != "command" || hook.Timeout != 4 {
		t.Fatalf("unexpected hook %+v", hook)
	}
	root := filepath.Join(t.TempDir(), "plugin root")
	if err := os.CopyFS(root, PluginFS); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, name := range []string{"sh", "sleep"} {
		path, err := exec.LookPath(name)
		if err == nil {
			if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if fake != "" {
		if err := os.WriteFile(filepath.Join(dir, "weft"), []byte("#!/bin/sh\n"+fake), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", hook.Command)
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = []string{"HOME=" + dir, "PATH=" + dir, "CLAUDE_PLUGIN_ROOT=" + root, "WEFT_PROJECT_ID=" + project}
	out, err := cmd.CombinedOutput()
	if err != nil || ctx.Err() != nil {
		t.Fatalf("hook failed: %v (%v): %s", err, ctx.Err(), out)
	}
	if err := syscall.Kill(-cmd.Process.Pid, 0); err != syscall.ESRCH {
		t.Fatalf("hook process group still present: %v", err)
	}
	if strings.Contains(fake, "lookup.pid") {
		raw, err := os.ReadFile(filepath.Join(dir, "lookup.pid"))
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 0 || syscall.Kill(pid, 0) != syscall.ESRCH {
			t.Fatalf("lookup was not reaped: %q", raw)
		}
		// The shell can wait for its own children only. After a group kill,
		// allow the OS to reap the orphaned grandchild within the same deadline.
		for syscall.Kill(-pid, 0) != syscall.ESRCH {
			select {
			case <-ctx.Done():
				t.Fatalf("lookup process group %d survived the deadline", pid)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	return string(out)
}

func decisionPage(page, scope string) string {
	return `[ "$*" = "decisions list --view requests --state pending --summary` + scope + `" ] || exit 1
printf '%s' '` + page + `'
`
}

func TestOpenDecisionsHookOutput(t *testing.T) {
	const want = "Pending operator decisions (2)\n- req-a [project demo] Ship on Friday?\n- req-b [project demo] Keep the beta?\n"
	for _, event := range []string{"SessionStart", "UserPromptSubmit"} {
		if got := decisionHook(t, event, decisionPage(want, " --project-id demo"), "demo"); got != want {
			t.Errorf("%s got %q, want %q", event, got, want)
		}
		if got := decisionHook(t, event, decisionPage("", ""), ""); got != "" {
			t.Errorf("empty page: %q", got)
		}
	}
	page := "Pending operator decisions (5+)\n" + strings.Repeat("- req-a [project demo] "+strings.Repeat("界", 240)+"\n", 5)
	got := decisionHook(t, "UserPromptSubmit", decisionPage(page, ""), "")
	if len(got) > 2048 || !utf8.ValidString(got) || !strings.Contains(got, "(5+)") || !strings.Contains(got, "req-a") || !strings.HasSuffix(got, "...\n") {
		t.Fatalf("bad bounded page (%d bytes): %.120s", len(got), got)
	}
}

func TestOpenDecisionsHookFailsOpen(t *testing.T) {
	hang := "echo $$ >lookup.pid; trap '' TERM; exec sleep 10"
	if runtime.GOOS == "darwin" {
		// macOS sh supports job control without a terminal. Exercise a
		// descendant that would otherwise keep the output pipe open.
		hang = "echo $$ >lookup.pid; trap '' TERM; sleep 10; exit 1"
	}
	for name, fake := range map[string]string{
		"missing":   "",
		"provider":  "echo private >&2; echo failed; exit 1",
		"malformed": "echo invalid",
		"timeout":   hang,
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			got := decisionHook(t, "UserPromptSubmit", fake, "")
			if got != "Weft: pending operator decisions unavailable.\n" {
				t.Fatalf("expected one notice, got %q", got)
			}
			if name == "timeout" && time.Since(start) < 2800*time.Millisecond {
				t.Fatal("lookup never reached its deadline")
			}
		})
	}
}
