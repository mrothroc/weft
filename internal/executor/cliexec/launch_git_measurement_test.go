package cliexec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

type launchGitTimingRow struct {
	Series     string    `json:"series"`
	Fixture    string    `json:"fixture"`
	Cache      string    `json:"version_cache"`
	Remotes    int       `json:"remotes"`
	Step       string    `json:"step"`
	Ordinal    int       `json:"ordinal"`
	Started    time.Time `json:"started_utc"`
	Finished   time.Time `json:"finished_utc"`
	DurationNS int64     `json:"duration_ns"`
	BudgetNS   int64     `json:"verification_budget_ns"`
	Outcome    string    `json:"outcome"`
	Censored   bool      `json:"censored"`
}

// TestLaunchGitMeasurements writes one first and one repeat verification in a
// single test process. Use a fresh process for every cold sample.
func TestLaunchGitMeasurements(t *testing.T) {
	output := os.Getenv("WEFT_LAUNCH_GIT_TIMINGS")
	if output == "" {
		t.Skip("set WEFT_LAUNCH_GIT_TIMINGS to a fresh absolute path outside the repository")
	}
	fixture := os.Getenv("WEFT_LAUNCH_GIT_CASE")
	root, remotes, wantRefusal := measurementLaunchGitFixture(t, fixture)
	encoder := json.NewEncoder(openLaunchGitTimings(t, output))
	series := os.Getenv("WEFT_LAUNCH_GIT_SERIES")
	for _, cache := range []string{"cold", "repeat"} {
		var rows []launchGitTimingRow
		hooks := launchGitHooks{observe: func(step launchGitStep, started, finished time.Time, outcome string) {
			label := string(step)
			if step == "" {
				label = "total"
			}
			rows = append(rows, launchGitTimingRow{
				Series: series, Fixture: fixture, Cache: cache, Remotes: remotes,
				Step: label, Ordinal: len(rows) + 1, Started: started.UTC(),
				Finished: finished.UTC(), DurationNS: finished.Sub(started).Nanoseconds(),
				BudgetNS: launchGitBudget.Nanoseconds(), Outcome: outcome,
			})
		}}
		prepared, err := prepareEngineLaunch(t.Context(), Invocation{Dir: root}, os.Environ(), time.Now(), hooks)
		prepared.Close(t.Context(), false, nil)
		censored := errors.Is(err, context.DeadlineExceeded) || slices.ContainsFunc(rows, func(row launchGitTimingRow) bool { return row.Outcome == "timeout" })
		for _, row := range rows {
			row.Censored = row.Outcome == "timeout" || (row.Step == "total" && censored)
			if err := encoder.Encode(row); err != nil {
				t.Fatalf("write timing row: %v", err)
			}
		}
		if censored {
			t.Logf("%s %s observation censored by the verification budget", fixture, cache)
			// A timed-out cold check need not have populated the version cache.
			if cache == "cold" {
				return
			}
			continue
		}
		var diagnosis *LaunchGitCompatibilityError
		if wantRefusal && !errors.As(err, &diagnosis) || !wantRefusal && err != nil {
			t.Fatalf("unexpected verification outcome for %s %s: %v", fixture, cache, err)
		}
	}
}

func measurementLaunchGitFixture(t *testing.T, fixture string) (string, int, bool) {
	t.Helper()
	if fixture == "native-nonrepo" {
		return t.TempDir(), 0, false
	}
	mode, count, ok := strings.Cut(fixture, "-")
	remotes, err := strconv.Atoi(count)
	if !ok || err != nil || (remotes != 0 && remotes != 1 && remotes != 16) ||
		(mode != "native" && mode != "fallback" && mode != "diagnosis") ||
		(mode != "native" && remotes == 0) {
		t.Fatal("set WEFT_LAUNCH_GIT_CASE to native-nonrepo, native-0, native-1, native-16, fallback-1, fallback-16, diagnosis-1 or diagnosis-16")
	}
	root := repositoryFixture(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	f := launchGitFixture{root: root, realGit: git, parentEnv: os.Environ()}
	var last string
	for i := 1; i <= remotes; i++ {
		last = fmt.Sprintf("remote-%02d", i)
		f.git(t, "remote", "add", last, "file:///fetch-fixture")
	}
	if mode == "diagnosis" {
		f.git(t, "config", "remote."+last+".pushurl", "file:///push-fixture")
	}
	if mode != "native" {
		installLaunchGitMetadata(t, "late-legacy", git)
		setGitFixtureControl(t, "LEGACY_REMOTE", last)
	}
	return root, remotes, mode == "diagnosis"
}

func openLaunchGitTimings(t *testing.T, path string) *os.File {
	t.Helper()
	if !filepath.IsAbs(path) {
		t.Fatal("WEFT_LAUNCH_GIT_TIMINGS must be absolute")
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repo, err := filepath.EvalSymlinks(filepath.Join(cwd, "../../.."))
	if err != nil {
		t.Fatal(err)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(repo, parent)
	if err != nil || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		t.Fatal("WEFT_LAUNCH_GIT_TIMINGS must be outside the repository")
	}
	file, err := os.OpenFile(filepath.Join(parent, filepath.Base(path)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G703 -- opt-in operator path, resolved and refused inside the repository above.
	if err != nil {
		t.Fatalf("open fresh timing file: %v", err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Errorf("close timing file: %v", err)
		}
	})
	return file
}
