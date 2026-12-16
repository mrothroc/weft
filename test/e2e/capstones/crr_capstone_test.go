package capstones

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/bundledprereq"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestCRRCapstone drives the composable release review (CRR) boundary through
// one assembled host: the review:code owner a release review recorded must
// match the active review:code provider at deploy time, so installing a
// user-tier weft-local after the bundled review makes the stale evidence
// undeployable until the review is re-run by the new active provider.
//
// It is a capstone because that mapping crosses real plugin-subprocess and
// provider-precedence boundaries: the host re-discovers plugins per process,
// and only the shipped binary can show that a user-tier copy becomes the
// serving identity and the active review:code owner.
//
// WEFT_CAPSTONE_BINARY selects the ONE binary for every subprocess, so the
// pre-release positive control can point the arm at a build from before this
// release and watch the assertions fail.
func TestCRRCapstone(t *testing.T) {
	host := e2eutil.ResolveCapstoneBinary(t)
	e2eutil.AttributeBinary(t, host.Binary)

	cpu, err := e2ehost.StartCPUCost()
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	t.Cleanup(func() {
		cost, err := cpu.Elapsed()
		if err != nil {
			t.Errorf("CRR CPU accounting: %v", err)
			return
		}
		// The capstone doc requires a calibration record only for the AH
		// affordability arm; this arm logs its measured cost instead.
		t.Logf("CRR capstone measured CPU: %.3fs wall=%s (no calibration record required)", cost.Seconds(), time.Since(started))
	})

	f := newCRRFixture(t, host.Binary)

	t.Run("bundled_review_records_bundled_owner", func(t *testing.T) {
		f.review(t, `["review.txt"]`)
		if got := f.evidenceOwner(t, "static"); got != (crrOwner{PluginID: "weft-local", DiscoverySource: "bundled", Component: "gates"}) {
			t.Fatalf("bundled review evidence owner=%+v want weft-local/bundled/gates", got)
		}
	})

	t.Run("user_tier_copy_is_serving_and_active", func(t *testing.T) {
		f.installUserTierWeftLocal(t)
		rows := f.pluginList(t)
		found := false
		for _, row := range rows {
			if row.Name == "weft-local" {
				found = true
				if row.Source != "user" {
					t.Fatalf("weft-local source=%q want user after user-tier install", row.Source)
				}
			}
		}
		if !found {
			t.Fatalf("plugin list missing weft-local: %+v", rows)
		}
		if got := f.releaseGetMetaOrigin(t); got != "user" {
			t.Fatalf("serving plugin origin=%q want user", got)
		}
	})

	t.Run("stale_bundled_evidence_refuses_deploy", func(t *testing.T) {
		r := f.cliResult(t, "releases", "update", "--release-id", f.release, "--status", "deployed")
		if r.Code != 1 {
			t.Fatalf("inactive-owner deploy exit=%d want 1\nstdout=%s\nstderr=%s", r.Code, r.Out, r.Err)
		}
		var envelope struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		// The CLI writes the structured refusal as the first stderr line, then
		// plugin build-version diagnostics and the human Error render. Parse the
		// envelope line rather than the whole stream.
		envelopeLine, _, _ := strings.Cut(r.Err, "\n")
		if err := json.Unmarshal([]byte(envelopeLine), &envelope); err != nil {
			t.Fatalf("deploy refusal is not a structured error: %v\nstderr=%s", err, r.Err)
		}
		if envelope.Code != "GATE_BLOCKED" {
			t.Fatalf("deploy refusal code=%q want GATE_BLOCKED: %s", envelope.Code, r.Err)
		}
		if !strings.Contains(envelope.Message, "was recorded by weft-local/bundled/gates, not the active review:code owner weft-local/user/gates") {
			t.Fatalf("deploy refusal does not name the inactive owner: %s", envelope.Message)
		}
		if status := f.releaseStatus(t); status != "in_progress" {
			t.Fatalf("refused deploy changed release status to %q", status)
		}
		if n := f.decisionCount(t); n != 0 {
			t.Fatalf("refused deploy wrote %d release_shipped decision row(s)", n)
		}
	})

	t.Run("user_review_then_clean_deploy", func(t *testing.T) {
		f.review(t, `["review.txt"]`)
		if got := f.evidenceOwner(t, "static"); got != (crrOwner{PluginID: "weft-local", DiscoverySource: "user", Component: "gates"}) {
			t.Fatalf("user-tier review evidence owner=%+v want weft-local/user/gates", got)
		}
		f.cli(t, "releases", "update", "--release-id", f.release, "--status", "deployed")
		if status := f.releaseStatus(t); status != "deployed" {
			t.Fatalf("release status=%q want deployed", status)
		}
		if n := f.decisionCount(t); n != 1 {
			t.Fatalf("deployed release has %d release_shipped decision row(s) want 1", n)
		}
	})
}

// crrOwner is one evidence owner tuple.
type crrOwner struct {
	PluginID        string `json:"plugin_id"`
	DiscoverySource string `json:"discovery_source"`
	Component       string `json:"component"`
}

type crrFixture struct {
	binary  string
	env     e2eutil.IsolatedEnv
	project string
	release string
}

// newCRRFixture builds a hermetic git-rooted project with its own HOME and
// bundled cache, then creates one in-progress release labeled for that repo.
func newCRRFixture(t *testing.T, binary string) *crrFixture {
	t.Helper()
	f := &crrFixture{binary: binary, env: e2eutil.NewIsolatedEnv(t)}
	f.env.Env = e2eutil.SetEnv(f.env.Env, "WEFT_MCP_DISABLE_STALENESS_CHECK", "1")

	ahGit(t, f.env.Root, f.env.Env, "init", "-q", "-b", "main")
	ahGit(t, f.env.Root, f.env.Env, "config", "commit.gpgsign", "false")
	// The release_shipped gate's git_state check refuses a deploy from a branch
	// with no upstream, so give the fixture a real bare remote and tracking branch.
	remote := filepath.Join(filepath.Dir(f.env.Root), "remote.git")
	ahGit(t, f.env.Root, f.env.Env, "init", "--bare", remote)
	f.write(t, "review.txt", "Harmless committed text.\n")
	f.write(t, ".gitignore", ".weft/\n")
	ahGit(t, f.env.Root, f.env.Env, "add", ".")
	ahGit(t, f.env.Root, f.env.Env, "commit", "-q", "-m", "fixture base")
	f.write(t, "review.txt", "Reviewed release change.\n")
	ahGit(t, f.env.Root, f.env.Env, "add", "review.txt")
	ahGit(t, f.env.Root, f.env.Env, "commit", "-q", "-m", "review candidate")
	ahGit(t, f.env.Root, f.env.Env, "remote", "add", "origin", remote)
	ahGit(t, f.env.Root, f.env.Env, "push", "-u", "origin", "main")

	// Materialize the bundled plugin before installing any user copy, so the
	// copy below is the bundled payload read through the fixture's own binary.
	f.pluginList(t)

	f.project = e2eutil.LocalID(t, e2eutil.DecodeObject(t, f.cli(t, "projects", "create", "--name", "CRR fixture")))
	f.release = e2eutil.LocalID(t, f.cliObject(t, "releases", "create", "--project-id", f.project, "--name", "CRR release", "--status", "in_progress", "--labels", "repo:"+filepath.Base(f.env.Root)))
	return f
}

func (f *crrFixture) write(t *testing.T, rel, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.env.Root, rel), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *crrFixture) cli(t *testing.T, args ...string) string {
	t.Helper()
	return f.env.CLI(t, f.binary, 0, args...).Out
}

func (f *crrFixture) cliObject(t *testing.T, args ...string) map[string]any {
	t.Helper()
	return e2eutil.DecodeObject(t, f.cli(t, args...))
}

func (f *crrFixture) cliResult(t *testing.T, args ...string) e2eutil.CommandResult {
	t.Helper()
	return e2eutil.ExecCommand(t, f.env.Root, f.env.Env, 30*time.Second, f.binary, args...)
}

// review runs one release-scoped code review at the current HEAD.
func (f *crrFixture) review(t *testing.T, files string) string {
	t.Helper()
	return f.cli(t, "code", "review", "--project-id", f.project, "--release-id", f.release, "--code-files", files, "--root", f.env.Root, "--base-ref", "HEAD^", "--guidance", "CRR fixture release change")
}

// installUserTierWeftLocal copies the materialized bundled plugin into the
// per-run HOME's user plugin tier, following the writeDiskPlugin approach.
func (f *crrFixture) installUserTierWeftLocal(t *testing.T) {
	t.Helper()
	cache := crrEnvValue(t, f.env.Env, "WEFT_BUNDLED_PLUGIN_CACHE")
	if cache == "" {
		t.Fatal("fixture env has no WEFT_BUNDLED_PLUGIN_CACHE")
	}
	src := filepath.Dir(bundledprereq.RequireMaterializedArtifact(t, cache, "plugin.yaml"))
	dst := filepath.Join(f.env.Home, ".weft", "plugins", "weft-local")
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	crrCopyTree(t, src, dst)
}

func (f *crrFixture) pluginList(t *testing.T) []struct {
	Name   string `json:"name"`
	Source string `json:"source"`
} {
	t.Helper()
	var rows []struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	}
	e2eutil.DecodeJSON(t, f.cli(t, "plugin", "list", "--output", "json"), &rows)
	return rows
}

// releaseGetMetaOrigin reads the serving plugin origin from a releases get
// response, which is the active provider's tier for this process.
func (f *crrFixture) releaseGetMetaOrigin(t *testing.T) string {
	t.Helper()
	var view struct {
		Meta struct {
			ServingPlugin struct {
				ID     string `json:"id"`
				Origin string `json:"origin"`
			} `json:"serving_plugin"`
		} `json:"_meta"`
	}
	e2eutil.DecodeJSON(t, f.cli(t, "releases", "get", "--release-id", f.release), &view)
	if view.Meta.ServingPlugin.ID != "weft-local" {
		t.Fatalf("serving plugin id=%q want weft-local", view.Meta.ServingPlugin.ID)
	}
	return view.Meta.ServingPlugin.Origin
}

func (f *crrFixture) releaseStatus(t *testing.T) string {
	t.Helper()
	status, _ := f.cliObject(t, "releases", "get", "--release-id", f.release)["status"].(string)
	return status
}

// evidenceOwner reads the recorded per-reviewer evidence owner tuple for the
// latest finalized attempt of one slot.
func (f *crrFixture) evidenceOwner(t *testing.T, slot string) crrOwner {
	t.Helper()
	db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(f.env.Root, ".weft", "sdlc.db"))
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()
	var raw string
	if err := db.QueryRow(`SELECT r.evidence_json FROM review_results r
		JOIN release_review_attempts a ON a.result_id=r.id
		WHERE r.release_id=? AND r.review_type='code' AND a.slot=? AND a.state='finalized'
		ORDER BY a.sequence DESC LIMIT 1`, f.release, slot).Scan(&raw); err != nil {
		t.Fatalf("read %s evidence: %v", slot, err)
	}
	var evidence struct {
		Owner crrOwner `json:"owner"`
	}
	if err := json.Unmarshal([]byte(raw), &evidence); err != nil {
		t.Fatalf("decode %s evidence %q: %v", slot, raw, err)
	}
	return evidence.Owner
}

func (f *crrFixture) decisionCount(t *testing.T) int {
	t.Helper()
	db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(f.env.Root, ".weft", "sdlc.db"))
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM release_review_decisions WHERE release_id=?`, f.release).Scan(&count); err != nil {
		t.Fatalf("count release_shipped decisions: %v", err)
	}
	return count
}

func crrEnvValue(t *testing.T, env []string, key string) string {
	t.Helper()
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k == key {
			return v
		}
	}
	return ""
}

func crrCopyTree(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	for _, entry := range entries {
		from := filepath.Join(src, entry.Name())
		to := filepath.Join(dst, entry.Name())
		if entry.IsDir() {
			if err := os.MkdirAll(to, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", to, err)
			}
			crrCopyTree(t, from, to)
			continue
		}
		info, err := entry.Info()
		if err != nil {
			t.Fatalf("stat %s: %v", from, err)
		}
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatalf("read %s: %v", from, err)
		}
		// #nosec G703 -- destination is inside the fixture's per-run HOME copy.
		if err := os.WriteFile(to, data, info.Mode().Perm()|0o400); err != nil {
			t.Fatalf("write %s: %v", to, err)
		}
	}
}
