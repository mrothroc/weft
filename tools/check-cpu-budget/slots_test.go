//go:build darwin || linux

package main

import (
	"bytes"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSlotsAndBudgetDefaults(t *testing.T) {
	for _, c := range []struct{ cpus, slots, budget int }{
		{8, 2, 3}, {10, 2, 4}, {16, 2, 7}, // unchanged defaults, including the M1 and the M4 gate host
		{4, 2, 1}, {3, 1, 1}, {2, 1, 1}, {1, 1, 1},
	} {
		if slots, budget := slotsAndBudget(c.cpus, defaultSlots, 0, 0); slots != c.slots || budget != c.budget {
			t.Fatalf("%d CPUs: %dx%d, want %dx%d", c.cpus, slots, budget, c.slots, c.budget)
		}
	}
}

func TestSlotsAndBudgetSweep(t *testing.T) {
	for cpus := 1; cpus <= 64; cpus++ {
		for configured := 1; configured <= 64; configured++ {
			slots, budget := slotsAndBudget(cpus, configured, 0, 0)
			if slots < 1 || budget < 1 || slots > configured {
				t.Fatalf("%d CPUs, N=%d: %dx%d", cpus, configured, slots, budget)
			}
			if cpus > 2 && slots*budget > cpus-2 {
				t.Fatalf("%d CPUs, N=%d: %dx%d exceeds %d", cpus, configured, slots, budget, cpus-2)
			}
			if configured == 1 && cpus > 2 && budget != cpus-2 {
				t.Fatalf("%d CPUs, N=1: budget %d", cpus, budget)
			}
			if _, capped := slotsAndBudget(cpus, configured, 1, 0); capped != 1 {
				t.Fatalf("caller GOMAXPROCS=1 raised to %d", capped)
			}
			for _, p := range []int{1, budget - 1, budget, budget + 1, 64} {
				if p < 1 {
					continue
				}
				if _, limited := slotsAndBudget(cpus, configured, 0, p); limited != min(budget, p) {
					t.Fatalf("%d CPUs, N=%d, -p=%d: budget %d", cpus, configured, p, limited)
				}
			}
		}
	}
}

// launcherShims provides getconf (10 CPUs) and a go builder that installs probe as the helper.
func launcherShims(t *testing.T, probe string) string {
	t.Helper()
	root := t.TempDir()
	// GNU getconf uses the leading-underscore spelling; BSD accepts the fallback.
	if err := os.WriteFile(filepath.Join(root, "getconf"), []byte("#!/bin/sh\n[ \"$1\" = _NPROCESSORS_ONLN ] || exit 2\necho 10\n"), 0700); err != nil { // #nosec G306 -- an executable shim in t.TempDir.
		t.Fatal(err)
	}
	// A fake builder creates a tiny executable that prints the effective bootstrap
	// environment. The CI bypass test separately proves no builder is necessary.
	builder := "#!/bin/sh\n[ \"$1\" = build ] || exit 2\ncp \"$CPU_TEST_EXEC\" \"$3\"\nchmod +x \"$3\"\n"
	if err := os.WriteFile(filepath.Join(root, "go"), []byte(builder), 0700); err != nil { // #nosec G306 -- an executable shim in t.TempDir.
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "probe"), []byte("#!/bin/sh\n"+probe), 0700); err != nil { // #nosec G306 -- an executable shim in t.TempDir.
		t.Fatal(err)
	}
	return root
}

func TestLauncherRefusesInvalidSlotCountOnEveryPath(t *testing.T) {
	shims := launcherShims(t, "exit 13\n")
	paths := map[string][]string{
		"active":  {"PATH=" + shims + ":/usr/bin:/bin", "CPU_TEST_EXEC=" + filepath.Join(shims, "probe")},
		"CI":      {"PATH=/nonexistent", "CI=true"},
		"actions": {"PATH=/nonexistent", "GITHUB_ACTIONS=true"},
		"opt-out": {"PATH=/nonexistent", "WEFT_CHECK_NO_CPU_LIMIT=1"},
		"nested":  {"PATH=/nonexistent", "WEFT_CHECK_CPU_ACTIVE=1"},
	}
	for name, env := range paths {
		for _, value := range []string{"0", "-1", "x", "2.5", "", "02", " 2"} {
			cmd := exec.Command("/bin/sh", "run", "/bin/sh", "-c", "exit 13")
			cmd.Env = append(slices.Clone(env), "WEFT_CHECK_CPU_SLOTS="+value)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(string(out), "CPU limiter: WEFT_CHECK_CPU_SLOTS must be a positive integer") {
				t.Fatalf("%s, WEFT_CHECK_CPU_SLOTS=%q: %v %s", name, value, err, out)
			}
		}
	}
}

func TestLauncherPassesSlotSettings(t *testing.T) {
	shims := launcherShims(t, "printf '%s\\n' \"$WEFT_CHECK_CPU_COUNT\" \"$WEFT_CHECK_CPU_SLOTS_CONFIGURED\" \"${WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS-unset}\"\n")
	for _, c := range []struct {
		env  []string
		want string
	}{
		{nil, "10\n\n\n"}, // the helper owns the default
		{[]string{"WEFT_CHECK_CPU_SLOTS=5", "GOMAXPROCS=3"}, "10\n5\n3\n"},
	} {
		cmd := exec.Command("/bin/sh", "run", "unused")
		cmd.Env = append([]string{"PATH=" + shims + ":/usr/bin:/bin", "CPU_TEST_EXEC=" + filepath.Join(shims, "probe")}, c.env...)
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != c.want {
			t.Fatalf("%v: %v %q, want %q", c.env, err, out, c.want)
		}
	}
}

// helperRun runs the helper in process against a private namespace and returns its
// exit status, the command's GOMAXPROCS (empty when it never ran) and the log.
func helperRun(t *testing.T, env map[string]string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	defaults := map[string]string{"WEFT_CHECK_CPU_COUNT": "10", "WEFT_CHECK_CPU_SLOTS_CONFIGURED": "", "WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS": "", "WEFT_CHECK_CPU_ORIGINAL_GOFLAGS": ""}
	for key, value := range defaults {
		if override, ok := env[key]; ok {
			value = override
		}
		t.Setenv(key, value)
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	marker := filepath.Join(dir, "gomaxprocs")
	code := runAt([]string{"sh", "-c", "printf %s \"$GOMAXPROCS\" > '" + marker + "'"}, filepath.Join(dir, "slots"))
	data, err := os.ReadFile(marker) // #nosec G304 -- a marker inside this test's t.TempDir.
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return code, string(data), logged.String()
}

func TestHelperComputesBudget(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want string
	}{
		{map[string]string{}, "4"},
		{map[string]string{"WEFT_CHECK_CPU_SLOTS_CONFIGURED": ""}, "4"},
		{map[string]string{"WEFT_CHECK_CPU_COUNT": "16"}, "7"},
		{map[string]string{"WEFT_CHECK_CPU_COUNT": "16", "WEFT_CHECK_CPU_SLOTS_CONFIGURED": "4"}, "3"},
		{map[string]string{"WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS": "3"}, "3"},
		{map[string]string{"WEFT_CHECK_CPU_ORIGINAL_GOFLAGS": "-p=2"}, "2"},
		{map[string]string{"WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS": "9"}, "4"},
	} {
		code, got, logged := helperRun(t, c.env)
		if code != 0 || got != c.want {
			t.Fatalf("%v: exit %d GOMAXPROCS %q, want %q: %s", c.env, code, got, c.want, logged)
		}
	}
}

func TestHelperRefusesInvalidSettings(t *testing.T) {
	for _, c := range []struct {
		key, value, message string
	}{
		{"WEFT_CHECK_CPU_SLOTS_CONFIGURED", "0", "CPU limiter: WEFT_CHECK_CPU_SLOTS must be a positive integer"},
		{"WEFT_CHECK_CPU_SLOTS_CONFIGURED", "02", "CPU limiter: WEFT_CHECK_CPU_SLOTS must be a positive integer"},
		{"WEFT_CHECK_CPU_SLOTS_CONFIGURED", strings.Repeat("9", 20), "CPU limiter: WEFT_CHECK_CPU_SLOTS must be a positive integer"},
		{"WEFT_CHECK_CPU_COUNT", "", "CPU limiter: invalid CPU count"},
		{"WEFT_CHECK_CPU_COUNT", "x", "CPU limiter: invalid CPU count"},
		{"WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS", "0", "CPU limiter: invalid GOMAXPROCS"},
		{"WEFT_CHECK_CPU_ORIGINAL_GOMAXPROCS", "x", "CPU limiter: invalid GOMAXPROCS"},
	} {
		code, ran, logged := helperRun(t, map[string]string{c.key: c.value})
		if code != 2 || ran != "" || !strings.Contains(logged, c.message) {
			t.Fatalf("%s=%q: exit %d ran %q log %q", c.key, c.value, code, ran, logged)
		}
	}
}

func TestDocRegion(t *testing.T) {
	region, err := docRegion()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"`WEFT_CHECK_CPU_SLOTS`", "`/tmp/weft-check-cpu-v1-<uid>`", "`weft-check-cpu slots=<N>`",
		"| 8 | 2 | 3 |", "| 10 | 2 | 4 |", "| 16 | 2 | 7 |",
		"CPU limiter: checks on this host are running with <stamp> CPU slots, but this check is configured for <N> (WEFT_CHECK_CPU_SLOTS)",
		"CPU limiter: unreadable slot stamp in /tmp/weft-check-cpu-v1-<uid>; it is rewritten when no check holds a slot",
	} {
		if !strings.Contains(region, want) {
			t.Fatalf("region lacks %q:\n%s", want, region)
		}
	}
}

func TestDocRegionFailsOnEmptyValue(t *testing.T) {
	facts := currentDocFacts()
	if _, err := renderDocRegion(facts); err != nil {
		t.Fatal(err)
	}
	for _, degrade := range []func(*docFacts){
		func(f *docFacts) { f.Variable = "" },
		func(f *docFacts) { f.Mismatch = "" },
		func(f *docFacts) { f.Rows = nil },
		func(f *docFacts) { f.Rows = []docRow{{CPUs: 8}} },
	} {
		degraded := currentDocFacts()
		degrade(&degraded)
		if _, err := renderDocRegion(degraded); err == nil {
			t.Fatalf("rendered degenerate facts %+v", degraded)
		}
	}
}

func TestDocRegionOnlyAsSoleArgument(t *testing.T) {
	var out bytes.Buffer
	if code := entry([]string{docRegionFlag}, &out); code != 0 || !strings.Contains(out.String(), "WEFT_CHECK_CPU_SLOTS") {
		t.Fatalf("exit %d: %q", code, out.String())
	}
	// With more arguments it is a supervised command like any other, so the helper
	// validates its environment instead of printing documentation.
	t.Setenv("WEFT_CHECK_CPU_COUNT", "")
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, args := range [][]string{{docRegionFlag, "x"}, {"echo", docRegionFlag}} {
		out.Reset()
		if code := entry(args, &out); code != 2 || out.Len() != 0 {
			t.Fatalf("%q: exit %d, printed %q", args, code, out.String())
		}
	}
}

func TestLauncherBuildsEveryHelperSource(t *testing.T) {
	launcher, err := os.ReadFile("run")
	if err != nil {
		t.Fatal(err)
	}
	var built []string
	for _, m := range regexp.MustCompile(`"\$source_dir/([^"]+)"`).FindAllStringSubmatch(string(launcher), -1) {
		built = append(built, m[1])
	}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	sources = slices.DeleteFunc(sources, func(name string) bool { return strings.HasSuffix(name, "_test.go") })
	slices.Sort(built)
	if !slices.Equal(built, sources) {
		t.Fatalf("launcher builds %v, package sources are %v", built, sources)
	}
}
