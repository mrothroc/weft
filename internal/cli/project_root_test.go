package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreplugin "wefthq.dev/weft/core/plugin"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func markProjectFixture(t *testing.T, root string) {
	t.Helper()
	state := filepath.Join(root, ".weft")
	if err := os.MkdirAll(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, projectMarker), nil, 0600); err != nil {
		t.Fatal(err)
	}
}

// canonicalTempDir returns a private temp dir as the physical path the project
// resolver reports, since macOS temp dirs sit behind a symlinked parent.
func canonicalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestProjectCandidateStoreEvidence(t *testing.T) {
	for _, test := range []struct {
		name, extra string
		files       []string
		home, found bool
	}{
		{name: "empty", found: true},
		{name: "empty-account-home", home: true},
		{name: "auth-and-store", files: []string{"auth.json", "quest.db", "weft.db"}, found: true},
		{name: "auth-store-and-cache", files: []string{"auth.json", "quest.db"}, extra: "cache"},
		{name: "runtime", files: []string{"process.yaml"}, extra: "runtime"},
		{name: "workers", files: []string{"process.yaml"}, extra: "workers"},
		{name: "workspace-bindings", files: []string{"process.yaml", "workspace-bindings.json"}},
		{name: "authorities", files: []string{"process.yaml"}, extra: "adhoc-authorities"},
		{name: "database-only", files: []string{"sdlc.db"}},
		{name: "legacy-init", files: []string{"config.json", "sdlc.db"}, extra: "workflows", found: true},
		{name: "git-account-home", extra: ".git", home: true, found: true},
		{name: "explicit-account-home", files: []string{projectMarker}, extra: "cache", home: true, found: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			home := t.TempDir()
			if test.home {
				home = root
			}
			homeInfo, err := os.Stat(home)
			if err != nil {
				t.Fatal(err)
			}
			state := filepath.Join(root, ".weft")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			for _, file := range test.files {
				if err := os.WriteFile(filepath.Join(state, file), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if test.extra != "" {
				dir := filepath.Join(state, test.extra)
				if test.extra == ".git" {
					dir = filepath.Join(root, ".git")
				}
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			// Inspect one candidate so a higher marker cannot affect the result.
			selected := projectCandidate(root, homeInfo).root
			t.Logf("candidate selected=%t", selected != "")
			if (selected != "") != test.found {
				t.Fatalf("candidate selected=%t, want %t", selected != "", test.found)
			}
		})
	}
}

func TestProjectRefusalGuidance(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_DB", "")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "bundles"))
	setExecutionCredentialRuntime(t)
	state := filepath.Join(root, ".weft")
	plug := filepath.Join(state, "plugins", "fixture")
	if err := os.MkdirAll(plug, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(home)
	if err != nil {
		t.Fatal(err)
	}
	if next := projectCandidate(home, info).storeRefusal("").Details["next_action"]; next != homeProjectGuidance {
		t.Fatalf("unexpected HOME guidance: %v", next)
	}
	manifest := "name: fixture\nversion: 1.0.0\ntransport: stdio\nbinary: ./absent\n" +
		"components:\n  storage:\n    enabled: true\n    capabilities:\n" +
		"      - name: " + coreplugin.ExecutionCredentialCapability + "\n        category: storage\n        trust: local\n" +
		"bundle:\n  tools:\n    - name: fixture_route\n      description: Fixture route\n      schema: {type: object}\n"
	if err := os.WriteFile(filepath.Join(plug, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	location := projectCandidate(root, info)
	if next := location.storeRefusal("").Details["next_action"]; next != pluginProjectGuidance {
		t.Fatalf("unexpected project plugin guidance: %v", next)
	}
	previous := activeProjectLocation
	activeProjectLocation = &location
	t.Cleanup(func() { activeProjectLocation = previous })
	t.Chdir(root)
	inputs := newInvocation().inputs
	for _, args := range [][]string{
		{"fixture_route"},
		{"--db", "selected.db", "fixture_route"},
		{"--db=selected.db", "fixture_route"},
	} {
		err := registerStartupForTest(args, inputs)
		var refusal *NavigationalError
		if !errors.As(err, &refusal) || refusal.Suggestion != credentialProjectGuidance {
			t.Errorf("%v: expected credential guidance from the refused command: %v", args, err)
		}
	}
	for _, args := range [][]string{
		{"--db", "fixture_route", "unknown"},
		{"--", "fixture_route"},
		{"unknown"},
	} {
		if err := registerStartupForTest(args, inputs); err != nil {
			t.Errorf("%v: unrelated input matched a refused declaration: %v", args, err)
		}
	}
	req := coreplugin.ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 3600}
	_, err = issueExecutionCredential(t.Context(), req, inputs)
	payload, marshalErr := json.Marshal(err)
	if marshalErr != nil || !strings.Contains(string(payload), credentialProjectGuidance) || !strings.Contains(string(payload), "NO_PROJECT_STORE") {
		t.Fatalf("expected credential guidance from issuance: %v %s", err, payload)
	}
	if _, err := os.Lstat(filepath.Join(home, "bundles")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused provider materialized a bundle: %v", err)
	}
}

func TestProjectCandidateWithoutHome(t *testing.T) {
	for _, name := range []string{"empty", "legacy"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			state := filepath.Join(root, ".weft")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			if name == "legacy" {
				if err := os.WriteFile(filepath.Join(state, "process.yaml"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			location := projectCandidate(root, nil)
			if location.root != "" {
				t.Fatalf("selected project root %q without HOME", location.root)
			}
			for _, want := range []string{"HOME could not be resolved", "set HOME", ".weft/project-root"} {
				if !strings.Contains(location.guidance, want) {
					t.Errorf("guidance %q does not contain %q", location.guidance, want)
				}
			}

			markProjectFixture(t, root)
			if marked := projectCandidate(root, nil); marked.root != root {
				t.Errorf("marked project root = %q, want %q", marked.root, root)
			}
		})
	}
}

func TestWorkerBackendRefusesNonCanonicalRoot(t *testing.T) {
	physical := canonicalTempDir(t)
	link := filepath.Join(canonicalTempDir(t), "project-link")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	if err := requireCanonicalWorkerRoot(physical); err != nil {
		t.Fatalf("canonical root refused: %v", err)
	}
	for name, root := range map[string]string{
		"symlinked": link,
		"relative":  "project",
		"unclean":   physical + string(filepath.Separator) + ".",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _, _, err := buildWorkerBackend(context.Background(), &daemon.Config{}, root, "", false, coreworker.WorkerIdentity{}, nil, nil, workerCredentialSelection{}, false)
			if err == nil || !strings.Contains(err.Error(), "worker project root") {
				t.Fatalf("buildWorkerBackend(%q) error = %v, want a non-canonical root refusal", root, err)
			}
		})
	}
}

// bindFixtureProject is a fixture's composition root: it binds the project
// located from the test process's own inputs, as Execute does for a command,
// so a handler invoked directly reads a bound project instead of capturing one.
// The returned function restores the previous binding.
func bindFixtureProject() func() {
	previous := activeProjectLocation
	location := locateProject(runtimepath.CaptureProcess())
	activeProjectLocation = &location
	return func() { activeProjectLocation = previous }
}

func bindProcessProject(t *testing.T) {
	t.Helper()
	t.Cleanup(bindFixtureProject())
}
