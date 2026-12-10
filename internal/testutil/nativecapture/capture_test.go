//go:build darwin || linux

package nativecapture_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/internal/testutil/nativecapture"
)

func TestNativeCaptureRecordsDistinctInvocations(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitfixture.Init(t, root, gitfixture.InitOptions{Message: "fixture"})
	wantGit := gitfixture.Run(t, root, "rev-parse", "--path-format=absolute", "--git-dir", "--git-common-dir", "--show-toplevel", "--symbolic-full-name", "HEAD") + "\n"
	binary, capture := nativecapture.NewNativeCapture(t, "printf 'fixture-output\\n'\n")
	var wantAll []string
	for n, args := range [][]string{{"exec", "", "space argument"}, {"exec", "resume", "session"}} {
		cmd := exec.Command(binary, args...)
		cmd.Dir = root
		cmd.Stdin = strings.NewReader("input")
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "fixture-output\n" {
			t.Fatalf("capture process: %v %q", err, out)
		}
		if got := nativecapture.NativeArgs(t, capture, n+1); !reflect.DeepEqual(got, args) {
			t.Fatalf("argv capture=%q want=%q", got, args)
		}
		for suffix, want := range map[string]string{"prompt": "input", "cwd": root + "\n", "git": wantGit} {
			got, err := os.ReadFile(nativecapture.CaptureFile(capture, n+1, suffix))
			if err != nil || string(got) != want {
				t.Fatalf("%s capture=%q want=%q err=%v", suffix, got, want, err)
			}
		}
		wantAll = append(wantAll, args...)
		if got := nativecapture.AllNativeArgs(t, capture); !reflect.DeepEqual(got, wantAll) {
			t.Fatalf("numbered capture overwritten/count lost: %q want=%q", got, wantAll)
		}
	}
}

func TestNamedCaptureKeepsIndependentCounters(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root := t.TempDir()
	gitfixture.Init(t, root, gitfixture.InitOptions{})
	directory := t.TempDir()
	for _, name := range []string{"first", "second"} {
		binary := nativecapture.NewNamedNativeCapture(t, directory, name, "printf '%s' \"$n\"\n")
		for invocation := 1; invocation <= 2; invocation++ {
			cmd := exec.Command(binary, "", "space argument")
			cmd.Dir = root
			cmd.Stdin = strings.NewReader("named input")
			out, err := cmd.CombinedOutput()
			if err != nil || string(out) != fmt.Sprint(invocation) {
				t.Fatalf("%s/%d: %q %v", name, invocation, out, err)
			}
			prefix := filepath.Join(directory, fmt.Sprintf("%s-%d", name, invocation))
			for suffix, want := range map[string]string{"argv": "\x00space argument\x00", "stdin": "named input"} {
				got, err := os.ReadFile(prefix + "." + suffix)
				if err != nil || string(got) != want {
					t.Fatalf("%s/%s: %q %v", prefix, suffix, got, err)
				}
			}
		}
	}
}

// TestNativeCaptureDeclaredReadinessIsNotCounted pins the readiness boundary: a
// declared readiness argv exits 0 before the counter or any capture file is
// written, so a probe is answered without being counted as an engine turn,
// while a work invocation is still counted and starts at 1.
func TestNativeCaptureDeclaredReadinessIsNotCounted(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitfixture.Init(t, root, gitfixture.InitOptions{Message: "fixture"})
	binary, capture := nativecapture.NewNativeCaptureWithReadiness(t, "printf 'fixture-output\\n'\n", "login", "status")
	probe := exec.Command(binary, "login", "status")
	probe.Dir = root
	if out, err := probe.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("declared readiness: %v %q, want exit 0 with no output", err, out)
	}
	if _, err := os.Stat(filepath.Join(capture, "count")); !os.IsNotExist(err) {
		t.Fatalf("declared readiness was counted as an invocation: %v", err)
	}
	work := exec.Command(binary, "exec", "-")
	work.Dir = root
	if out, err := work.CombinedOutput(); err != nil || string(out) != "fixture-output\n" {
		t.Fatalf("work invocation: %v %q", err, out)
	}
	if got := nativecapture.NativeArgs(t, capture, 1); !reflect.DeepEqual(got, []string{"exec", "-"}) {
		t.Fatalf("work argv = %q, want the readiness invocation not to shift numbering", got)
	}
}

// TestNativeCaptureBinaryIsWarmedBeforeUse pins the capture binary to the
// shared fake-engine writer. The Codex adapter's version probe has a fixed
// budget; an unwarmed, freshly written executable pays the OS first-exec check
// inside that budget and, under load, times the probe out before the fixture
// body ever runs.
func TestNativeCaptureBinaryIsWarmedBeforeUse(t *testing.T) {
	binary, capture := nativecapture.NewNativeCapture(t, "printf 'fixture-output\\n'\n")
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "WEFT_FAKE_ENGINE_WARMUP") {
		t.Fatalf("capture binary was not written through executortest.WriteFakeEngine:\n%s", data)
	}
	if _, err := os.Stat(filepath.Join(capture, "count")); !os.IsNotExist(err) {
		t.Fatalf("the warm-up run must not record an invocation: %v", err)
	}
}
