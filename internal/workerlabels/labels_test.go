package workerlabels

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/worker"
)

// errHostname is an injected failure for the os.Hostname seam in fallback tests.
var errHostname = errors.New("hostname unavailable")

// initGitRepo creates a minimal git repo at path. Skips the test if `git` is
// not on PATH so unit suites stay portable.
func initGitRepo(t *testing.T, path string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skipf("git not available: %v", err)
	}
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	cmd := exec.Command("git", "-C", path, "init", "-q")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init failed: %v\n%s", err, out)
	}
}

func TestDeriveShape(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "project")
	initGitRepo(t, repoDir)

	plainDir := filepath.Join(t.TempDir(), "not-a-repo")
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatalf("mkdir plain dir: %v", err)
	}

	cases := []struct {
		name   string
		labels map[string]string
		want   string
	}{
		{"git worktree selects persistent", map[string]string{worker.ProjectRootLabel: repoDir}, ShapePersistentProject},
		{"missing project_root selects ephemeral", map[string]string{"region": "us-east-1"}, ShapeEphemeralSandbox},
		{"empty project_root selects ephemeral", map[string]string{worker.ProjectRootLabel: ""}, ShapeEphemeralSandbox},
		{"dangling project_root selects ephemeral", map[string]string{worker.ProjectRootLabel: filepath.Join(t.TempDir(), "nope")}, ShapeEphemeralSandbox},
		{"non-git directory selects ephemeral", map[string]string{worker.ProjectRootLabel: plainDir}, ShapeEphemeralSandbox},
		{"nil labels selects ephemeral", nil, ShapeEphemeralSandbox},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DeriveShape(tc.labels); got != tc.want {
				t.Fatalf("DeriveShape = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestSelfHostedLabels covers the acceptance criterion: a worker surfaces a
// NON-EMPTY class+shape label map (not an empty map).
func TestSelfHostedLabels(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "project")
	initGitRepo(t, repoDir)

	t.Run("git root advertises persistent_project", func(t *testing.T) {
		labels := SelfHostedLabels(repoDir)
		if len(labels) == 0 {
			t.Fatal("SelfHostedLabels returned an empty map")
		}
		if labels[LabelClass] != ClassSelfHosted {
			t.Errorf("class = %q, want %q", labels[LabelClass], ClassSelfHosted)
		}
		if labels[LabelShape] != ShapePersistentProject {
			t.Errorf("shape = %q, want %q", labels[LabelShape], ShapePersistentProject)
		}
		if labels[worker.ProjectRootLabel] != repoDir {
			t.Errorf("project_root = %q, want %q", labels[worker.ProjectRootLabel], repoDir)
		}
	})

	t.Run("empty root still advertises class+shape", func(t *testing.T) {
		labels := SelfHostedLabels("")
		if labels[LabelClass] != ClassSelfHosted {
			t.Errorf("class = %q, want %q", labels[LabelClass], ClassSelfHosted)
		}
		if labels[LabelShape] != ShapeEphemeralSandbox {
			t.Errorf("shape = %q, want %q", labels[LabelShape], ShapeEphemeralSandbox)
		}
		// project_root key present even when empty, preserving dispatch routing.
		if _, ok := labels[worker.ProjectRootLabel]; !ok {
			t.Error("project_root label key must be present even when empty")
		}
	})
}

// TestSelfHostedRegistrationLabels_IncludesHostAndMode is the core acceptance
// criterion: a registered self-managed worker's labels carry host=<real
// hostname> and a valid mode, on top of the class+shape+project_root set.
func TestSelfHostedRegistrationLabels_IncludesHostAndMode(t *testing.T) {
	repoDir := filepath.Join(t.TempDir(), "project")
	initGitRepo(t, repoDir)

	realHost, err := os.Hostname()
	if err != nil {
		t.Fatalf("os.Hostname: %v", err)
	}
	if realHost == "" {
		t.Skip("os.Hostname returned empty; cannot assert real-hostname label")
	}

	labels := SelfHostedRegistrationLabels(repoDir, ModeHeadless)

	if got := labels[LabelHost]; got != realHost {
		t.Errorf("host = %q, want real hostname %q", got, realHost)
	}
	if labels[LabelHost] == "" {
		t.Error("host label must be non-empty")
	}
	if got := labels[LabelMode]; got != ModeHeadless {
		t.Errorf("mode = %q, want %q", got, ModeHeadless)
	}
	if got := labels[LabelClass]; got != ClassSelfHosted {
		t.Errorf("class = %q, want %q", got, ClassSelfHosted)
	}
	if got := labels[LabelShape]; got != ShapePersistentProject {
		t.Errorf("shape = %q, want %q", got, ShapePersistentProject)
	}
	if got := labels[worker.ProjectRootLabel]; got != repoDir {
		t.Errorf("project_root = %q, want %q", got, repoDir)
	}
}

// TestSelfHostedRegistrationLabels_DistinctHostsAcrossWorkers asserts the
// local-vs-remote distinction: two self-managed workers on DIFFERENT hosts get
// DISTINCT host labels. The hostname seam is injected per worker to simulate
// two machines from a single-machine unit test.
func TestSelfHostedRegistrationLabels_DistinctHostsAcrossWorkers(t *testing.T) {
	orig := hostnameFn
	t.Cleanup(func() { hostnameFn = orig })

	hostnameFn = func() (string, error) { return "host-alpha", nil }
	alpha := SelfHostedRegistrationLabels("", ModeForeground)

	hostnameFn = func() (string, error) { return "host-beta", nil }
	beta := SelfHostedRegistrationLabels("", ModeForeground)

	if alpha[LabelHost] != "host-alpha" {
		t.Errorf("worker A host = %q, want %q", alpha[LabelHost], "host-alpha")
	}
	if beta[LabelHost] != "host-beta" {
		t.Errorf("worker B host = %q, want %q", beta[LabelHost], "host-beta")
	}
	if alpha[LabelHost] == beta[LabelHost] {
		t.Fatalf("two workers on different hosts must have distinct host labels; both = %q", alpha[LabelHost])
	}
}

// TestHostname_IsRealHostnameNotConstant proves the host label is derived from
// os.Hostname and is not a hard-coded literal: with the default seam, Hostname
// equals os.Hostname and is not any of the vocabulary constants.
func TestHostname_IsRealHostnameNotConstant(t *testing.T) {
	want, err := os.Hostname()
	if err != nil || want == "" {
		t.Skip("os.Hostname unavailable; cannot assert real-hostname derivation")
	}
	got := Hostname()
	if got != want {
		t.Errorf("Hostname() = %q, want real hostname %q", got, want)
	}
	if got == "" {
		t.Fatal("Hostname() returned empty")
	}
	for _, literal := range []string{LabelHost, LabelMode, ModeForeground, ModeHeadless, ClassSelfHosted, "unknown"} {
		if got == literal {
			t.Errorf("Hostname() = %q must not be a hard-coded vocabulary constant", got)
		}
	}
}

// TestHostname_FallbackSentinel covers the os.Hostname error branch: the label
// is still present as the "unknown" sentinel, never empty and never fabricated.
func TestHostname_FallbackSentinel(t *testing.T) {
	orig := hostnameFn
	t.Cleanup(func() { hostnameFn = orig })

	hostnameFn = func() (string, error) { return "", errHostname }
	if got := Hostname(); got != "unknown" {
		t.Errorf("Hostname() on error = %q, want %q", got, "unknown")
	}

	hostnameFn = func() (string, error) { return "", nil }
	if got := Hostname(); got != "unknown" {
		t.Errorf("Hostname() on empty = %q, want %q", got, "unknown")
	}
}

func TestNormalizeMode(t *testing.T) {
	cases := map[string]string{
		ModeForeground: ModeForeground,
		ModeHeadless:   ModeHeadless,
		"":             ModeForeground,
		"bogus":        ModeForeground,
	}
	for in, want := range cases {
		if got := NormalizeMode(in); got != want {
			t.Errorf("NormalizeMode(%q) = %q, want %q", in, got, want)
		}
	}
}
