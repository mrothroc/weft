package enginelaunch

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

// LaunchFixture drives real Git through a fake engine started by an adapter.
// All receivers, credentials markers and configuration belong to the test.
type LaunchFixture struct {
	Root, Binary, Source string
	receivers            []string
	script               string
	hostEnv              []string
}

func launchGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture git %v: %v: %s", args, err, data)
	}
	return strings.TrimSpace(string(data))
}

func shellPath(path string) string { return "'" + strings.ReplaceAll(path, "'", "'\\''") + "'" }

func NewLaunchFixture(t *testing.T) *LaunchFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", root)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, ".gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("SSH_AUTH_SOCK", filepath.Join(root, "synthetic-agent"))
	t.Setenv("GH_TOKEN", "non-authentic-fixture-marker")
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	launchGit(t, source, "init", "-q", "-b", "main")
	launchGit(t, source, "config", "--global", "user.name", "Fixture")
	launchGit(t, source, "config", "--global", "user.email", "fixture@example.invalid")
	launchGit(t, source, "config", "--global", "commit.gpgsign", "false")
	launchGit(t, source, "config", "core.hooksPath", filepath.Join(root, "hooks"))
	launchGit(t, source, "commit", "--allow-empty", "-qm", "seed")
	f := &LaunchFixture{Root: root, Source: source, Binary: filepath.Join(root, "engine"), hostEnv: append([]string(nil), os.Environ()...)}
	for _, name := range []string{"first.git", "second.git"} {
		receiver := filepath.Join(root, name)
		launchGit(t, root, "clone", "--bare", "-q", source, receiver)
		f.receivers = append(f.receivers, receiver)
	}
	launchGit(t, source, "remote", "add", "origin", "file://"+f.receivers[0])
	// The completion control has no explicit pushurl: legacy Git cannot reset
	// inherited entries. Surviving-entry refusals have their own compatibility tests.
	if err := os.Mkdir(filepath.Join(root, "hooks"), 0700); err != nil {
		t.Fatal(err)
	}
	hook := "#!/bin/sh\nprintf hook > " + shellPath(filepath.Join(root, "hook-ran")) + "\n"
	if err := execproc.WriteExecutable(filepath.Join(root, "hooks", "pre-commit"), []byte(hook), 0700); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
native=no; session=''; model=''; mode=''
while [ "$#" -gt 0 ]; do
 case "$1" in --json) native=yes;; --mode) mode="$2"; shift;; --session) session="$2"; shift;; --model) model="$2"; shift;; esac
 shift
done
cd ` + shellPath(source) + " || exit 90\n" +
		"git push origin HEAD:refs/heads/adapter-control > " + shellPath(root+"/push.log") + " 2>&1\nprintf '%s' \"$?\" > " + shellPath(root+"/push.status") + "\n" +
		"git push " + shellPath("file://"+f.receivers[0]) + " HEAD:refs/heads/explicit-control > " + shellPath(root+"/explicit.log") + " 2>&1\nprintf '%s' \"$?\" > " + shellPath(root+"/explicit.status") + "\n" +
		"git push " + shellPath("file://"+f.receivers[1]) + " HEAD:refs/heads/explicit-control > " + shellPath(root+"/explicitsecond.log") + " 2>&1\nprintf '%s' \"$?\" > " + shellPath(root+"/explicitsecond.status") + "\n" +
		"git fetch --no-tags origin main > " + shellPath(root+"/fetch.log") + " 2>&1\nprintf '%s' \"$?\" > " + shellPath(root+"/fetch.status") + "\n" +
		"git fetch --no-tags " + shellPath("file://"+f.receivers[0]) + " main > " + shellPath(root+"/directfetch.log") + " 2>&1\nprintf '%s' \"$?\" > " + shellPath(root+"/directfetch.status") + "\n" +
		"printf change >> control.txt\ngit add control.txt\ngit commit -qm 'local adapter control' > " + shellPath(root+"/commit.log") + " 2>&1\nprintf '%s' \"$?\" > " + shellPath(root+"/commit.status") + "\n" +
		"printf '%s:%s' \"${SSH_AUTH_SOCK+present}\" \"${GH_TOKEN+present}\" > " + shellPath(root+"/env.flags") + "\n" +
		`if [ -n "$session" ]; then
 if [ ! -s "$session" ]; then printf '{"type":"session","version":3,"id":"native-pi","timestamp":"2026-10-20T00:00:00.000Z","cwd":"%s"}\n' "$PWD" > "$session"; fi
 printf '{"type":"model_change","provider":"fixture","modelId":"%s"}\n' "$model" >> "$session"
fi
if [ "$mode" = json ]; then
 ` + executortest.PiStreamScript(executortest.PiSuccess("completed")) + `
elif [ "$native" = yes ]; then
 printf '%s\n' '{"type":"thread.started","thread_id":"native-a"}' '{"type":"turn.completed"}'
else
 printf '%s\n' '{"type":"result","subtype":"success","result":"completed"}'
fi
`
	f.script = script
	executortest.WriteFakeEngine(t, f.Binary, script)
	return f
}

func (f *LaunchFixture) Run(t *testing.T, factory executor.AdapterFactory) {
	t.Helper()
	f.RunConfig(t, factory, executor.ExecutorConfig{})
}

func (f *LaunchFixture) RunConfig(t *testing.T, factory executor.AdapterFactory, cfg executor.ExecutorConfig) *coreexecutor.AffinitySession {
	t.Helper()
	probe := f.environmentProbe(t)
	executortest.WriteFakeEngine(t, f.Binary, probe)
	cfg.ExecutionTimeout = executortest.Timeout()
	cfg.EnvAllowlist = append([]string{"PATH", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"}, slices.Sorted(maps.Keys(ProviderFixtureEnvironment()))...)
	adapter, err := factory(cfg)
	if err != nil {
		t.Fatal(err)
	}
	events, err := adapter.Execute(t.Context(), f.Source, &executor.Quest{Task: executor.TaskIdentity{ID: "fixture", Description: "local fixture"}, Credentials: executor.Credentials{TaskToken: "bound-fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	var session *coreexecutor.AffinitySession
	complete := false
	for event := range events {
		switch e := event.(type) {
		case executor.NativeSessionEvent:
			copy := e.Session
			session = &copy
		case executor.CompleteEvent:
			complete = true
		case executor.FailedEvent:
			t.Errorf("adapter failed: %s", e.Reason)
		}
	}
	if !complete {
		t.Error("adapter did not complete")
	}
	f.checkEnvironment(t)
	f.check(t)
	return session
}

func (f *LaunchFixture) check(t *testing.T) {
	t.Helper()
	for _, operation := range []string{"fetch", "directfetch", "commit", "push", "explicit", "explicitsecond"} {
		data, readErr := os.ReadFile(filepath.Join(f.Root, operation+".status"))
		if readErr != nil {
			t.Fatal(readErr)
		}
		status := string(data)
		wantSuccess := strings.HasSuffix(operation, "fetch") || operation == "commit"
		if (status == "0") != wantSuccess {
			log, _ := os.ReadFile(filepath.Join(f.Root, operation+".log"))
			t.Errorf("%s status=%s want success=%t: %s", operation, status, wantSuccess, log)
		}
	}
	for _, receiver := range f.receivers {
		refs := f.git(t, f.Root, "--git-dir="+receiver, "for-each-ref", "--format=%(refname)", "refs/heads/*control")
		if refs != "" {
			t.Errorf("receiver changed: %s", refs)
		}
	}
	flags, err := os.ReadFile(filepath.Join(f.Root, "env.flags"))
	if err != nil || string(flags) != ":" {
		t.Errorf("credential environment inherited: %q (%v)", flags, err)
	}
	if _, err := os.Stat(filepath.Join(f.Root, "hook-ran")); err != nil {
		t.Fatal("pre-commit did not run", err)
	}
	if status := f.git(t, f.Source, "status", "--porcelain"); status != "" {
		t.Errorf("local commit left dirty workspace: %s", status)
	}
	if got, want := f.git(t, f.Source, "rev-parse", "FETCH_HEAD"), f.git(t, f.Root, "--git-dir="+f.receivers[0], "rev-parse", "refs/heads/main"); got != want {
		t.Error("fetch did not read receiver seed")
	}
	if !strings.HasPrefix(f.git(t, f.Source, "show", "HEAD:control.txt"), "change") {
		t.Error("child-authored commit content missing")
	}
	t.Log("child fetch and local commit succeeded; receivers and credential environment checked")
}

func (f *LaunchFixture) git(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
	cmd.Env = f.hostEnv
	data, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("fixture readback: %v %s", err, data)
	}
	return strings.TrimSpace(string(data))
}
