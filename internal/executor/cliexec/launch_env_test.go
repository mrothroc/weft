package cliexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor/engineenv"
	"wefthq.dev/weft/internal/testutil/enginelaunch"
)

func envMap(env []string) map[string]string {
	result := map[string]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		result[key] = value
	}
	return result
}

// These helpers drive the production preparation and close scratch after
// preparation-only checks. Tests that spawn a child use Run.
func prepareLaunchEnv(ctx context.Context, inv Invocation, inherited []string) ([]string, error) {
	return prepareLaunchEnvStarted(ctx, inv, inherited, time.Now())
}

func prepareLaunchEnvStarted(ctx context.Context, inv Invocation, inherited []string, started time.Time) ([]string, error) {
	prepared, err := prepareEngineLaunch(ctx, inv, inherited, started, launchGitHooks{})
	prepared.Close(ctx, false, nil)
	return prepared.Env, err
}

func TestAdhocReferenceBootstrapExcludedFromEngines(t *testing.T) {
	if err := engineenv.ValidateAllowlist([]string{"WEFT_ADHOC_REFERENCE_BOOTSTRAP"}); err == nil {
		t.Fatal("host bootstrap could be opted into by the engine")
	}
}

func TestLaunchReservedGitAndForgeNames(t *testing.T) {
	for _, name := range append(slices.Clone(enginelaunch.PushCredentialFixtureNames), enginelaunch.RepositorySelectorFixtureNames...) {
		if err := engineenv.ValidateAllowlist([]string{name}); err == nil {
			t.Errorf("reserved name %s can be opted in", name)
		}
	}
}

func TestLaunchConfigResetsAndPreservesFetch(t *testing.T) {
	f := newLaunchGitFixture(t, "modern")
	root := f.root
	f.git(t, "config", "remote.origin.url", "file:///fixture")
	for _, url := range []string{"file:///first", "file:///second"} {
		f.git(t, "config", "--add", "remote.origin.pushurl", url)
	}
	baseEnv := os.Environ()
	setup := execproc.Run(t.Context(), execproc.Spec{Binary: "git", Dir: root, Env: baseEnv, ReplaceEnv: true, Args: []string{"config", "credential.https://fixture.invalid.helper", "!touch helper-ran"}})
	if setup.Err != nil {
		t.Fatal("helper fixture setup failed")
	}
	env, err := prepareLaunchEnv(t.Context(), Invocation{AdapterKind: "codex", GitWorkspace: root}, baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	result := execproc.Run(t.Context(), execproc.Spec{Binary: "git", Dir: root, Env: env, ReplaceEnv: true, Args: []string{"remote", "get-url", "--push", "--all", "origin"}})
	if result.Err != nil || result.Stdout != deniedPushURL+"\n" {
		t.Fatalf("push destination not reset: %+v", result)
	}
	result = execproc.Run(t.Context(), execproc.Spec{Binary: "git", Dir: root, Env: env, ReplaceEnv: true, Args: []string{"remote", "get-url", "origin"}})
	if result.Err != nil || result.Stdout != "file:///fixture\n" {
		t.Fatal("fetch URL changed")
	}
	result = execproc.Run(t.Context(), execproc.Spec{Binary: "git", Dir: root, Env: env, ReplaceEnv: true, Args: []string{"credential", "fill"}, Stdin: strings.NewReader("url=https://fixture.invalid/repo\n\n")})
	if result.Class != execproc.ExitError {
		t.Fatal("noninteractive credential query unexpectedly succeeded")
	}
	if _, err := os.Stat(filepath.Join(root, "helper-ran")); !os.IsNotExist(err) {
		t.Fatal("configured credential helper ran")
	}
	values := envMap(env)
	if _, present := values["GIT_ALLOW_PROTOCOL"]; present {
		t.Fatal("fetch transport denied")
	}

}

func TestLaunchDiscoveryBoundedAndSanitized(t *testing.T) {
	for _, mode := range []string{"stderr", "output", "deadline", "corrupt"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nprintf 'private-path-and-metadata' >&2\nexit 1\n"
			switch mode {
			case "output":
				script = "#!/bin/sh\nhead -c 40000 /dev/zero\n"
			case "deadline":
				script = "#!/bin/sh\nsleep 10\n"
			case "corrupt":
				script = "#!/bin/sh\nprintf 'bad\\rname\\n'\n"
			}
			if err := os.WriteFile(filepath.Join(root, "git"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
			ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
			defer cancel()
			_, err := prepareLaunchEnv(ctx, Invocation{GitWorkspace: root, Timeout: time.Minute}, os.Environ())
			if !errors.Is(err, errLaunchGit) {
				t.Fatalf("unsanitized/missing error: %v", err)
			}
			if mode == "deadline" && ctx.Err() != context.DeadlineExceeded {
				t.Fatal("dispatch deadline was not used")
			}
		})
	}
}
