//go:build unix

package pluginserver

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const designChild = "weft-design-case"
const designReceipt = "design-case-complete "

// The test executable can exit successfully without matching a single
// subtest. Require a positive acknowledgement as well as a clean TestMain.
func checkDesignResult(output, want string, err error) error {
	if err != nil {
		return fmt.Errorf("design child: %w", err)
	}
	count := 0
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, designReceipt) {
			if line != designReceipt+want {
				return fmt.Errorf("unexpected design completion %q", line)
			}
			count++
		}
	}
	if count != 1 {
		return fmt.Errorf("got %d completions for %s", count, want)
	}
	return nil
}

func TestDesignChildCompletion(t *testing.T) {
	good := designReceipt + "case cache\n"
	if err := checkDesignResult(good, "case cache", nil); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{"PASS\n", "SKIP\n", good + good, designReceipt + "case other"} {
		if checkDesignResult(output, "case cache", nil) == nil {
			t.Fatalf("accepted %q", output)
		}
	}
	if checkDesignResult(good, "case cache", context.Canceled) == nil {
		t.Fatal("ignored child failure")
	}
}

func designCache(base string) error {
	got, err := plugin.BundledCacheRoot()
	if err != nil {
		return err
	}
	if want := base + runtimepath.BundledCacheGenerationSuffix; got != want {
		return fmt.Errorf("design cache %q, expected %q", got, want)
	}
	return nil
}

func TestDesignCaseAmbientCache(t *testing.T) {
	base := filepath.Join(t.TempDir(), "cache")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", base)
	f := newCoordFixture(t)
	if err := designCache(base); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(t.TempDir(), "other"))
	if !slices.Contains(f.environ(t), "WEFT_BUNDLED_PLUGIN_CACHE="+base) {
		t.Fatal("fixture lost its original cache")
	}
	if err := designCache(base); err == nil || !strings.Contains(err.Error(), "design cache") {
		t.Fatalf("wrong cache was not detected: %v", err)
	}
}

// Only the wrappers run in parallel. Each body changes process-wide HOME
// and cache settings, so it runs serially in its own copy of this binary.
func runDesignCase(t *testing.T, name string, slots chan struct{}, body func(*testing.T)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		args := flag.Args()
		if len(args) > 0 && args[0] == designChild {
			if len(args) != 3 || args[1] != t.Name() {
				t.Fatalf("invalid design child arguments %q", args)
			}
			executeDesignCase(t, args[2], body, true)
			return
		}
		// Keep instrumented statements in the process writing the coverage profile.
		if testing.CoverMode() != "" {
			executeDesignCase(t, designCaseDir(t), body, false)
			return
		}
		t.Parallel()
		slots <- struct{}{}
		t.Cleanup(func() { <-slots })
		launchDesignCase(t, designCaseDir(t))
	})
}

func launchDesignCase(t *testing.T, dir string) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	parent, leaf, ok := strings.Cut(t.Name(), "/")
	if !ok {
		t.Fatal("design case requires a named subtest")
	}
	selector := "^" + regexp.QuoteMeta(parent) + "$/^" + regexp.QuoteMeta(leaf) + "$"
	flags := []string{"-test.count=1", "-test.run=" + selector}
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
		flags = append(flags, "-test.timeout="+time.Until(deadline).String())
	}
	cmd := exec.CommandContext(ctx, binary, append(flags, "--", designChild, t.Name(), dir)...)
	// Force TestMain to create its own runtime while retaining worker keychain isolation.
	env := slices.DeleteFunc(os.Environ(), func(v string) bool { return strings.HasPrefix(v, runtimeenv.MarkerEnv+"=") })
	cmd.Env = runtimeenv.WorkerEnv(env)
	output, err := cmd.CombinedOutput()
	if failure := checkDesignResult(string(output), t.Name()+" "+dir, err); failure != nil {
		t.Fatalf("%v\n%s", failure, output)
	}
}

func designCaseDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func executeDesignCase(t *testing.T, dir string, body func(*testing.T), child bool) {
	t.Helper()
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "cache")
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", base)
	if err := designCache(base); err != nil {
		t.Fatal(err)
	}
	returned := false
	// Registered before fixture construction so teardown failures veto success.
	t.Cleanup(func() {
		if err := designCache(base); err != nil {
			t.Error(err)
		}
		if child && returned && !t.Failed() && !t.Skipped() {
			fmt.Println(designReceipt + t.Name() + " " + dir)
		}
	})
	body(t)
	returned = true
}
