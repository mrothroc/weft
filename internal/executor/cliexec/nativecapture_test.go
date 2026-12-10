//go:build darwin || linux

package cliexec

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/testutil/nativecapture"
)

func TestLaunchPreservesNativeCapture(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitfixture.Init(t, root, gitfixture.InitOptions{Message: "fixture"})
	binary, capture := nativecapture.NewNativeCapture(t, "printf 'recorded'\n")
	wantGit := gitfixture.Run(t, root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--show-toplevel", "--symbolic-full-name", "HEAD") + "\n"
	args := []string{"exec", "", "space argument"}
	for _, kind := range []string{"codex", "pi", "opencode", "claude"} {
		t.Run(kind, func(t *testing.T) {
			result := Run(t.Context(), Invocation{AdapterKind: kind, Binary: binary, Args: args, Dir: root, Stdin: strings.NewReader("capture input")})
			if result.Err != nil || result.ExitCode != 0 || result.Stdout != "recorded" {
				t.Fatalf("recorder launch failed: %v exit=%d stdout=%q", result.Err, result.ExitCode, result.Stdout)
			}
		})
	}
	for n := 1; n <= 4; n++ {
		if got := nativecapture.NativeArgs(t, capture, n); !reflect.DeepEqual(got, args) {
			t.Fatalf("invocation %d args=%q want=%q", n, got, args)
		}
		for suffix, want := range map[string]string{"prompt": "capture input", "cwd": root + "\n", "git": wantGit} {
			got, err := os.ReadFile(nativecapture.CaptureFile(capture, n, suffix))
			if err != nil || string(got) != want {
				t.Fatalf("invocation %d %s=%q want=%q err=%v", n, suffix, got, want, err)
			}
		}
	}
}
