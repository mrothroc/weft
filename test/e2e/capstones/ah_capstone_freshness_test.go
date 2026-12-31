package capstones

import (
	"context"
	"debug/buildinfo"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// installCopiesBuiltArtifact matches the install recipe's copy of the built
// ./weft into INSTALL_DIR, with the destination quoted or not.
var installCopiesBuiltArtifact = regexp.MustCompile(`(?m)^\t@?install weft ("\$\(INSTALL_DIR\)/weft"|\$\(INSTALL_DIR\)/weft)$`)

func ahCopyHost(t *testing.T, h ahHost) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "weft")
	if err := os.WriteFile(p, []byte(e2eutil.ReadTestFile(t, h.binary)), 0700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Minute)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	e2eutil.AttributeBinary(t, p)
	return p
}

func ahRefusal(t *testing.T, r ahTool, m *ahMCP, state, reason string) {
	t.Helper()
	if !r.bad || r.refusal == nil {
		t.Fatalf("expected daemon_stale refusal: %+v", r)
	}
	ahFields(t, r.refusal, map[string]any{"error": "daemon_stale", "freshness": state, "reason": reason})
	r.evidence(t, m, state)
	ahFields(t, r.fresh, map[string]any{"reason": reason})
	for k, v := range r.fresh {
		if flat, exists := r.refusal[k]; exists && flat != v {
			t.Errorf("nested/flat freshness mismatch %s: %v != %v", k, v, flat)
		}
	}
	t.Logf("refusal envelope=%v", r.refusal)
}

func ahFreshness(t *testing.T, h ahHost) {
	t.Run("a_stale_before_process_start", func(t *testing.T) {
		s := h.owned(t)
		f := e2eutil.NewIsolatedEnv(t)
		binary := ahCopyHost(t, h)
		ahGit(t, s.Source, f.Env, "commit", "--allow-empty", "-qm", "AH revision mismatch")
		t.Cleanup(func() { ahGit(t, s.Source, f.Env, "reset", "--hard", s.Revision) })
		head := ahGit(t, s.Source, f.Env, "rev-parse", "HEAD")
		if head == s.Revision {
			t.Fatal("instrument failure: revision did not advance")
		}
		launched := time.Now()
		m := ahStartMCP(t, binary, f, false)
		r := m.docs(t, "get", "platform-overview")
		ahRefusal(t, r, m, "stale", "source_revision_mismatch")
		ahFields(t, r.refusal, map[string]any{"build_revision": s.Revision, "source_revision": head, "source_root": s.Source})
		info, err := os.Stat(binary)
		if err != nil {
			t.Fatal(err)
		}
		daemon, err := time.Parse(time.RFC3339Nano, r.refusal["daemon_started"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Before(launched) || !info.ModTime().Before(daemon) {
			t.Fatal("stale-at-boot instrument: mtime must predate launch and daemon_started")
		}
	})
	t.Run("b_rebuilt_after_boot", func(t *testing.T) {
		h.owned(t)
		f := e2eutil.NewIsolatedEnv(t)
		binary := ahCopyHost(t, h)
		m := ahStartMCP(t, binary, f, false)
		initial := m.docs(t, "get", "platform-overview")
		if initial.bad {
			t.Fatalf("initial admission failed: %+v", initial)
		}
		replacement := binary + ".replacement"
		if err := os.WriteFile(replacement, []byte(e2eutil.ReadTestFile(t, binary)), 0700); err != nil {
			t.Fatal(err)
		}
		stamp := time.Now().Add(4 * time.Second)
		if err := os.Chtimes(replacement, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, binary); err != nil {
			t.Fatal(err)
		}
		if e2eutil.HashString(e2eutil.ReadTestFile(t, binary)) != e2eutil.HashString(e2eutil.ReadTestFile(t, h.binary)) {
			t.Fatal("replacement bytes differ")
		}
		// Observe admission on the original session. The cache lifetime is
		// envelope evidence, never a shutdown signal or a retry deadline.
		wait, stop := context.WithTimeout(m.ctx, 40*time.Second)
		defer stop()
		poll := time.NewTicker(250 * time.Millisecond)
		defer poll.Stop()
		for {
			r := m.docs(t, "get", "platform-overview")
			if r.bad {
				ahRefusal(t, r, m, "stale", "binary_rebuilt_after_start")
				break
			}
			select {
			case <-wait.Done():
				t.Fatalf("rebuilt-after-boot: expected daemon_stale refusal: %v (last admission %v)", wait.Err(), r.fresh)
			case <-poll.C:
			}
		}
	})
	t.Run("c_unverifiable_source", func(t *testing.T) {
		s := h.owned(t)
		f := e2eutil.NewIsolatedEnv(t)
		binary := ahCopyHost(t, h)
		private := ahGit(t, s.Source, f.Env, "rev-parse", "--absolute-git-dir")
		moved := s.Source + "-hidden"
		if err := os.Rename(s.Source, moved); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.Rename(moved, s.Source); err != nil {
				t.Fatal(err)
			}
		})
		// A rename leaves the private registration behind, ruling out clean teardown.
		if info, err := os.Stat(private); err != nil || !info.IsDir() {
			t.Fatalf("expected retained worktree registration at %q: %v", private, err)
		}
		m := ahStartMCP(t, binary, f, false)
		ahRefusal(t, m.docs(t, "get", "platform-overview"), m, "unverifiable", "source_repository_invalid")
		h.observe("mcp_refusal", -1, "unverifiable")
	})
	t.Run("d_install_recipe_convergence_artifact", func(t *testing.T) {
		recipe := ahRecipe(t, h, "install")
		first, _, _ := strings.Cut(recipe, "\n")
		deps := strings.Fields(strings.TrimPrefix(first, "install:"))
		found := false
		for _, d := range deps {
			found = found || d == "build"
		}
		// The copy must install the artifact build produced. The Makefile may
		// quote the destination (an INSTALL_DIR containing spaces), which
		// does not change what is copied.
		if !found || !installCopiesBuiltArtifact.MatchString(recipe) || strings.Contains(recipe, "go build") || strings.Contains(recipe, "go install") {
			t.Fatalf("install convergence: build dependency or same-artifact copy missing: %s", recipe)
		}
	})
}

func ahEnvelope(t *testing.T, h ahHost) {
	for _, tc := range []struct {
		name, topic   string
		disabled, bad bool
	}{{"admitted_success", "platform-overview", false, false}, {"admitted_tool_error", "ah-no-such-topic", false, true}, {"explicit_opt_out", "platform-overview", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := e2eutil.NewIsolatedEnv(t)
			if !tc.bad {
				dir := filepath.Join(f.Root, ".weft/plugins/envelopeprobe")
				ahDocManifest(t, dir, "envelopeprobe", "    - {topic: ah-envelope, description: Envelope body, path: body.md}\n")
				ahWrite(t, filepath.Join(dir, "body.md"), "AH body bytes preserved.\n")
				tc.topic = "ah-envelope"
			}
			m := ahStartMCP(t, h.binary, f, tc.disabled)
			r := m.docs(t, "get", tc.topic)
			state := "current"
			if tc.disabled {
				state = "disabled"
			}
			r.evidence(t, m, state)
			if r.bad != tc.bad {
				t.Fatalf("tool error=%t want=%t: %+v", r.bad, tc.bad, r)
			}
			if tc.disabled {
				ahFields(t, r.fresh, map[string]any{"reason": "staleness_check_disabled", "evaluation_mode": "disabled"})
			}
			if !tc.bad && r.body != "AH body bytes preserved.\n" {
				t.Fatalf("original body changed: %q", r.body)
			}
			if r.body == "" {
				t.Fatal("original content lost")
			}
		})
	}
	t.Run("refusal_shape", func(t *testing.T) {
		s := h.owned(t)
		f := e2eutil.NewIsolatedEnv(t)
		ahGit(t, s.Source, f.Env, "commit", "--allow-empty", "-qm", "AH refusal envelope")
		t.Cleanup(func() { ahGit(t, s.Source, f.Env, "reset", "--hard", s.Revision) })
		m := ahStartMCP(t, h.binary, f, false)
		ahRefusal(t, m.docs(t, "get", "platform-overview"), m, "stale", "source_revision_mismatch")
	})
}

func ahLinked(t *testing.T, h ahHost) {
	t.Run("clean_make_build_is_current", func(t *testing.T) {
		s := h.owned(t)
		f := e2eutil.NewIsolatedEnv(t)
		if ahGit(t, s.Source, f.Env, "rev-parse", "HEAD") != s.Revision {
			t.Fatal("owned source revision changed")
		}
		info, err := buildinfo.ReadFile(h.binary)
		if err != nil {
			t.Fatal(err)
		}
		stamped := false
		for _, setting := range info.Settings {
			if setting.Key == "-ldflags" {
				stamped = strings.Contains(setting.Value, "developmentBuildRevision="+s.Revision) && strings.Contains(setting.Value, "developmentBuildModified=false")
			}
		}
		if !stamped {
			t.Error("linked-worktree make build: development linker revision/dirtiness absent")
		}
		m := ahStartMCP(t, h.binary, f, false)
		r := m.docs(t, "get", "platform-overview")
		r.evidence(t, m, "current")
		if r.bad {
			t.Fatal("linked-worktree make build: expected current/source")
		}
		ahFields(t, r.fresh, map[string]any{"evaluation_mode": "source"})
	})
	t.Run("build_recipe_stamp_artifact", func(t *testing.T) {
		recipe := ahRecipe(t, h, "build")
		for _, s := range []string{"-X wefthq.dev/weft/internal/mcp.developmentBuildRevision=$$weft_revision", "-X wefthq.dev/weft/internal/mcp.developmentBuildModified=$$weft_modified"} {
			if !strings.Contains(recipe, s) {
				t.Errorf("development build stamp missing: %s", s)
			}
		}
	})
}
