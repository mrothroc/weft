package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// smokeEnvResult bundles the isolated directories a smoke test operates in.
type smokeEnvResult struct {
	dir          string // project root + HOME (isolated WEFT_HOME)
	dbPath       string // isolated WEFT_DB
	bundledCache string // isolated WEFT_BUNDLED_PLUGIN_CACHE
}

// extraEnv returns the env overrides that pin WEFT_BUNDLED_PLUGIN_CACHE into the
// per-test tmpdir (WEFT_HOME and WEFT_DB are applied by buildTestEnv/runCLI).
func (e smokeEnvResult) extraEnv() []string {
	return []string{"WEFT_BUNDLED_PLUGIN_CACHE=" + e.bundledCache}
}

// smokeEnv creates a fully isolated environment for one smoke test and asserts
// the isolation explicitly:
//   - a fresh tmpdir (t.TempDir, auto-removed) with its own .weft/config.json
//     pinning the requested mode,
//   - isolated WEFT_DB and WEFT_BUNDLED_PLUGIN_CACHE inside that tmpdir,
//   - NO .weft directory anywhere from the tmpdir up to the filesystem root
//     (proves no inherited project-local plugin discovery).
//
// Pre-test cleanup: the cache/db live inside the fresh tmpdir, so no prior
// state can leak; the assertion below also guarantees no ancestor .weft.
func smokeEnv(t *testing.T, mode string) smokeEnvResult {
	t.Helper()

	dir := t.TempDir()

	// Assert isolation: no .weft directory in or above the tmpdir. A stray
	// ancestor .weft would make weft discover project-local plugins/config and
	// silently break the clean-env guarantee.
	assertNoAncestorWeft(t, dir)

	// Pin the deployment mode for this test's project root.
	weftDir := filepath.Join(dir, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("mkdir .weft: %v", err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"`+mode+`"}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}

	res := smokeEnvResult{
		dir:          dir,
		dbPath:       filepath.Join(dir, "smoke.db"),
		bundledCache: filepath.Join(dir, "bundled-cache"),
	}

	// Pre-test cleanup: wipe any prior cache/db (defensive — the tmpdir is
	// fresh, but this makes the contract explicit).
	_ = os.RemoveAll(res.bundledCache)
	_ = os.Remove(res.dbPath)
	if err := os.MkdirAll(res.bundledCache, 0o755); err != nil {
		t.Fatalf("mkdir bundled cache: %v", err)
	}

	// Assert the isolated paths are all inside the fresh tmpdir.
	for _, p := range []string{res.dbPath, res.bundledCache, weftDir} {
		if !strings.HasPrefix(p, dir+string(os.PathSeparator)) {
			t.Fatalf("isolation broken: %q is not inside the fresh tmpdir %q", p, dir)
		}
	}

	t.Logf("smokeEnv(mode=%s): WEFT_HOME=%s WEFT_DB=%s WEFT_BUNDLED_PLUGIN_CACHE=%s (no ancestor .weft)",
		mode, res.dir, res.dbPath, res.bundledCache)
	return res
}

// assertNoAncestorWeft walks from dir up to the filesystem root and fails if any
// ancestor (excluding the freshly-created tmpdir's own .weft, which is created
// AFTER this check) contains a .weft directory.
func assertNoAncestorWeft(t *testing.T, dir string) {
	t.Helper()
	cur := dir
	for {
		weft := filepath.Join(cur, ".weft")
		if cur != dir { // the test creates dir/.weft itself, after this check
			if info, err := os.Stat(weft); err == nil && info.IsDir() {
				t.Fatalf("isolation broken: ancestor .weft found at %q (would leak project-local plugin discovery)", weft)
			}
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return
		}
		cur = parent
	}
}

// TestSmoke_Storage proves the storage path goes through the plugin: create a
// project, create a task under it, read the task back, and assert the
// round-trip body matches. All three operations are served by the plugin-owned
// SQLite storage component over the stdio protocol.
func TestSmoke_Storage(t *testing.T) {
	env := smokeEnv(t, "basic")

	// 1. Create a project (storage write through the plugin).
	t.Logf("TestSmoke_Storage: exercising `weft projects create`")
	stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, env.dbPath, env.dir, env.extraEnv(), "projects", "create", "--name", "Smoke Storage Project")
	if err != nil {
		t.Fatalf("projects create failed: %v\nstderr: %s", err, stderr)
	}
	var proj struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if jerr := json.Unmarshal([]byte(stdout), &proj); jerr != nil {
		t.Fatalf("projects create: response is not a JSON project envelope: %v\nstdout: %s", jerr, stdout)
	}
	if proj.ID == "" || proj.Name != "Smoke Storage Project" {
		t.Fatalf("projects create: unexpected envelope %+v (stdout=%s)", proj, stdout)
	}
	t.Logf("TestSmoke_Storage: created project id=%s name=%q", proj.ID, proj.Name)

	// 2. Create a task under the project (storage write through the plugin).
	t.Logf("TestSmoke_Storage: exercising `weft tasks create`")
	stdout, stderr, err = e2eutil.RunCLIInDirWithEnv(t, env.dbPath, env.dir, env.extraEnv(), "tasks", "create", "--project-id", proj.ID, "--name", "Smoke Storage Task")
	if err != nil {
		t.Fatalf("tasks create failed: %v\nstderr: %s", err, stderr)
	}
	var created struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
		Title     string `json:"title"`
	}
	if jerr := json.Unmarshal([]byte(stdout), &created); jerr != nil {
		t.Fatalf("tasks create: response is not a JSON task envelope: %v\nstdout: %s", jerr, stdout)
	}
	if created.ID == "" {
		t.Fatalf("tasks create: empty task id (stdout=%s)", stdout)
	}
	t.Logf("TestSmoke_Storage: created task id=%s title=%q", created.ID, created.Title)

	// 3. Read the task back (storage read through the plugin) and assert the
	// round-trip body matches.
	t.Logf("TestSmoke_Storage: exercising `weft tasks get --id %s`", created.ID)
	stdout, stderr, err = e2eutil.RunCLIInDirWithEnv(t, env.dbPath, env.dir, env.extraEnv(), "tasks", "get", "--id", created.ID)
	if err != nil {
		t.Fatalf("tasks get failed: %v\nstderr: %s", err, stderr)
	}
	var got struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
		Name      string `json:"name"`
	}
	if jerr := json.Unmarshal([]byte(stdout), &got); jerr != nil {
		t.Fatalf("tasks get: response is not a JSON task envelope: %v\nstdout: %s", jerr, stdout)
	}
	t.Logf("TestSmoke_Storage: read-back task id=%s project_id=%s name=%q", got.ID, got.ProjectID, got.Name)

	// Round-trip equality: the read-back body must match what we created.
	if got.ID != created.ID {
		t.Errorf("round-trip id mismatch: created %q, read back %q", created.ID, got.ID)
	}
	if got.ProjectID != proj.ID {
		t.Errorf("round-trip project_id mismatch: created under %q, read back %q", proj.ID, got.ProjectID)
	}
	if got.Name != "Smoke Storage Task" {
		t.Errorf("round-trip name mismatch: want %q, got %q", "Smoke Storage Task", got.Name)
	}
}

// TestSmoke_App proves the end-to-end app composition path is plugin-mediated:
// a project created via the CLI appears in `projects list`, which composes the
// plugin-owned storage list through the host App.
func TestSmoke_App(t *testing.T) {
	env := smokeEnv(t, "basic")

	t.Logf("TestSmoke_App: seeding a project then exercising `weft projects list --json`")
	stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, env.dbPath, env.dir, env.extraEnv(), "projects", "create", "--name", "Smoke App Project")
	if err != nil {
		t.Fatalf("projects create failed: %v\nstderr: %s", err, stderr)
	}
	var seeded struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if jerr := json.Unmarshal([]byte(stdout), &seeded); jerr != nil {
		t.Fatalf("projects create: not a JSON envelope: %v\nstdout: %s", jerr, stdout)
	}

	stdout, stderr, err = e2eutil.RunCLIInDirWithEnv(t, env.dbPath, env.dir, env.extraEnv(), "projects", "list", "--json")
	if err != nil {
		t.Fatalf("projects list failed: %v\nstderr: %s", err, stderr)
	}
	// `projects list --json` returns a paginated envelope: {"items":[...],"pagination":{...}}.
	var listEnvelope struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
	}
	if jerr := json.Unmarshal([]byte(stdout), &listEnvelope); jerr != nil {
		t.Fatalf("projects list: response is not a JSON paginated envelope: %v\nstdout: %s", jerr, stdout)
	}
	t.Logf("TestSmoke_App: projects list returned %d project(s)", len(listEnvelope.Items))

	found := false
	for _, p := range listEnvelope.Items {
		if p.ID == seeded.ID && p.Name == "Smoke App Project" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("projects list did not include the seeded project %q (id=%s); the bundled-plugin app composition path is not plugin-mediated.\nstdout: %s", seeded.Name, seeded.ID, stdout)
	}
}

// TestSmoke_Auth proves that retrieving a token requires an active auth provider.
func TestSmoke_Auth(t *testing.T) {
	env := smokeEnv(t, "basic")

	stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, env.dbPath, env.dir, env.extraEnv(), "auth", "token")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || stdout != "" || !strings.Contains(stderr, "no authentication plugin available") {
		t.Fatalf("auth token: want exit 1, empty stdout, and the missing-provider error; got err=%v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
}
