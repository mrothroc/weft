package capstones

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type ahSource struct {
	Schema     int    `json:"schema"`
	Root       string `json:"root"`
	Source     string `json:"source"`
	Repository string `json:"repository"`
	Binary     string `json:"binary"`
	Revision   string `json:"revision"`
	SHA256     string `json:"sha256"`
}

type ahHost struct {
	observations map[string]ahObservation
	binary       string
	source       *ahSource
	problem      string
}

func ahAcquireBinary(t *testing.T) ahHost {
	t.Helper()
	binary, root := os.Getenv("WEFT_CAPSTONE_BINARY"), os.Getenv("WEFT_AH_SOURCE_FIXTURE")
	if binary == "" {
		root = t.TempDir()
		t.Cleanup(func() {
			//nolint:gosec // G703: default acquisition owns this t.TempDir; override fixtures never enter this cleanup.
			if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					//nolint:gosec // G122: private fixture, no concurrent writers; WalkDir does not follow directory symlinks.
					return os.Chmod(path, 0700)
				}
				return nil
			}); err != nil {
				t.Errorf("fixture cleanup permissions: %v", err)
			}
		})
		checkout := e2eutil.FindRepoRoot()
		before := ahCheckoutState(t, checkout)
		r := e2eutil.ExecCommand(t, checkout, os.Environ(), 5*time.Minute, "python3", "-B", filepath.Join(checkout, "test/e2e/testdata/ah/prepare.py"), checkout, root)
		t.Logf("acquisition: %s\n%s", r.Out, r.Err)
		if after := ahCheckoutState(t, checkout); after != before {
			t.Fatalf("acquisition wrote into the checked-out tree %s\nbefore:\n%s\nafter:\n%s", checkout, before, after)
		}
		r.Expect(t, 0)
		binary = filepath.Join(root, "source/weft")
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("instrument failure: WEFT_CAPSTONE_BINARY must be absolute")
	}
	h := ahHost{binary: binary, observations: map[string]ahObservation{}}
	e2eutil.AttributeBinary(t, binary)
	if root == "" {
		h.problem = "instrument failure: supplied binary requires WEFT_AH_SOURCE_FIXTURE ownership.json for source mutation"
		return h
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(root, temp+string(os.PathSeparator)) {
		t.Fatal("instrument failure: source fixture is outside temporary root")
	}
	var s ahSource
	if err = json.Unmarshal([]byte(e2eutil.ReadTestFile(t, filepath.Join(root, "ownership.json"))), &s); err != nil {
		t.Fatal(err)
	}
	if s.Schema != 1 || s.Root != root || s.Source != filepath.Join(root, "source") || s.Repository != filepath.Join(root, "repository") || s.Binary != filepath.Join(s.Source, "weft") || s.SHA256 != e2eutil.HashString(e2eutil.ReadTestFile(t, binary)) || s.SHA256 != e2eutil.HashString(e2eutil.ReadTestFile(t, s.Binary)) {
		t.Fatal("instrument failure: ownership manifest/path/digest mismatch")
	}
	for _, p := range []string{s.Source, s.Repository} {
		canonical, e := filepath.EvalSymlinks(p)
		if e != nil || canonical != p {
			t.Fatalf("instrument failure: aliased source %s: %v", p, e)
		}
	}
	f := e2eutil.NewIsolatedEnv(t)
	common := strings.TrimSpace(e2eutil.ExecCommand(t, s.Source, f.Env, 10*time.Second, "git", "rev-parse", "--git-common-dir").Out)
	resolvedCommon, commonErr := filepath.EvalSymlinks(common)
	if commonErr != nil || resolvedCommon != common || common != filepath.Join(s.Repository, ".git") {
		t.Fatalf("instrument failure: common Git directory %q outside owned repository", common)
	}
	if _, err = os.ReadFile(filepath.Join(s.Source, ".git")); err != nil {
		t.Fatalf("instrument failure: source must be a linked worktree: %v", err)
	}
	if ahGit(t, s.Source, f.Env, "status", "--porcelain") != "" || ahGit(t, s.Source, f.Env, "rev-parse", "HEAD") != s.Revision {
		t.Fatal("instrument failure: source fixture is dirty or advanced")
	}
	h.source = &s
	return h
}

// ahCheckoutState captures every tracked and untracked entry in the checkout,
// plus ignored entries under the AH fixture data, so a helper that drops a
// __pycache__ into the tree cannot hide behind an ignore rule.
func ahCheckoutState(t *testing.T, root string) string {
	t.Helper()
	state := func(label string, args ...string) string {
		out := ahGit(t, root, os.Environ(), args...)
		if out == "" {
			out = "(clean)"
		}
		return label + "\n" + out + "\n"
	}
	return state("checkout status:", "status", "--porcelain", "--untracked-files=all") +
		state("test/e2e/testdata status (ignored included):", "status", "--porcelain", "--untracked-files=all", "--ignored", "--", "test/e2e/testdata")
}

func ahGit(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	args = append([]string{"-c", "core.hooksPath=/dev/null"}, args...)
	r := e2eutil.ExecCommand(t, dir, env, 15*time.Second, "git", args...)
	r.Expect(t, 0)
	return strings.TrimSpace(r.Out)
}

func (h ahHost) owned(t *testing.T) *ahSource {
	t.Helper()
	if h.source == nil {
		t.Fatal(h.problem)
	}
	return h.source
}

// Artifact assertions read executable recipe lines only, never comment matches.
// Installation is never executed; the same-artifact contract is not an install proof.
func ahRecipe(t *testing.T, h ahHost, target string) string {
	t.Helper()
	root := e2eutil.FindRepoRoot()
	if h.source != nil {
		root = h.source.Source
	}
	lines := strings.Split(e2eutil.ReadTestFile(t, filepath.Join(root, "Makefile")), "\n")
	var body []string
	active := false
	for _, line := range lines {
		if strings.HasPrefix(line, target+":") {
			active = true
			body = append(body, line)
			continue
		}
		if !active {
			continue
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") || strings.HasPrefix(strings.TrimSpace(line), "@#") {
			continue
		}
		if !strings.HasPrefix(line, "\t") {
			break
		}
		body = append(body, line)
	}
	return strings.Join(body, "\n")
}
