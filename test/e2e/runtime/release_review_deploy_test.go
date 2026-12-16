package runtime

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Exercises the bundled provider over the real CLI, with no cloud credentials or raw review writes.
func TestLocalReleaseReviewDeploy(t *testing.T) {
	testLocalReleaseReviewDeploy(t, false)
}

func TestLocalReleaseCommandReviewDeploy(t *testing.T) {
	testLocalReleaseReviewDeploy(t, true)
}

func testLocalReleaseReviewDeploy(t *testing.T, command bool) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	weftHome := t.TempDir()
	// Resolve ONE binary for every subprocess, honoring WEFT_CAPSTONE_BINARY so a
	// reviewer can point this test at a positive-control build. HeadBinary would
	// instead refuse a differing override, and StartMCPWithEnv would ignore it.
	binary := e2eutil.ResolveCapstoneBinary(t).Binary
	remote := filepath.Join(t.TempDir(), "remote.git")
	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git(filepath.Dir(remote), "init", "--bare", remote)
	git(root, "init", "-b", "main")
	git(root, "config", "commit.gpgsign", "false")
	git(root, "config", "user.name", "Fixture")
	git(root, "config", "user.email", "fixture@example.invalid")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "review.txt"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("Harmless committed text.\n")
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".weft/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git(root, "add", ".")
	git(root, "commit", "-m", "fixture")
	git(root, "remote", "add", "origin", remote)
	git(root, "push", "-u", "origin", "main")
	env := []string{"HOME=" + home, "WEFT_HOME=" + weftHome, "PATH=" + os.Getenv("PATH"), "WEFT_NO_KEYCHAIN=1", "WEFT_PLUGIN_ENV_MODE=enforce", "WEFT_MCP_DISABLE_STALENESS_CHECK=1", "WEFT_BUNDLED_PLUGIN_CACHE=" + e2eutil.BundledCacheDir}
	call := func(args ...string) (string, string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = root
		cmd.Env = env
		var out, diag strings.Builder
		cmd.Stdout = &out
		cmd.Stderr = &diag
		err := cmd.Run()
		t.Logf("CLI %v: err=%v stdout=%s stderr=%s", args, err, out.String(), diag.String())
		return out.String(), diag.String(), err
	}
	ok := func(args ...string) string {
		t.Helper()
		out, diag, err := call(args...)
		e2eutil.RequireCommandSuccess(t, append([]string{binary}, args...), out, diag, err)
		return out
	}
	if command {
		env = append(env, "WEFT_GATE_SCRIPT_ROOT="+installCommandReviewer(t, home))
	}
	ok("--version")
	ok("init")
	if _, err := os.Stat(filepath.Join(root, ".weft")); err != nil {
		t.Fatal("project did not get its own .weft", err)
	}
	status := ok("plugin", "list")
	if !strings.Contains(status, "weft-local") {
		t.Fatalf("bundled provider absent: %s", status)
	}
	help := ok("code", "review", "--help")
	if !strings.Contains(help, "--release-id") || !strings.Contains(help, "Deterministic local") {
		t.Fatalf("scoped bundled help missing: %s", help)
	}
	unscoped := ok("code", "review", "--code-files", "review.txt", "--root", root, "--guidance", "unscoped compatibility")
	if !strings.Contains(unscoped, `"provider":"weft-local"`) {
		t.Fatalf("unscoped local compatibility failed: %s", unscoped)
	}
	project := e2eutil.ExtractID(t, ok("projects", "create", "--name", "Release contract"))
	release := e2eutil.ExtractID(t, ok("releases", "create", "--project-id", project, "--name", "Release", "--status", "in_progress", "--labels", "repo:"+filepath.Base(root)))
	deployRefused := func(reason string) {
		t.Helper()
		out, diag, err := call("releases", "update", "--release-id", release, "--status", "deployed")
		if err == nil || !strings.Contains(out+diag, "code_review") || !strings.Contains(out+diag, reason) {
			t.Fatalf("wrong deploy refusal %s: %v %s %s", reason, err, out, diag)
		}
		got := ok("releases", "get", "--release-id", release)
		if !strings.Contains(got, "in_progress") {
			t.Fatalf("refused deploy changed release: %s", got)
		}
	}
	review := func(files string) (string, error) {
		out, _, err := call("code", "review", "--project-id", project, "--release-id", release, "--code-files", files, "--root", root, "--guidance", "Complete fixture release file set")
		return out, err
	}
	if command {
		const policy = `version: 1
reviewers:
  - {id: static, kind: static}
  - id: command
    kind: command
    provider: {plugin_id: command-reviewer, discovery_source: user, component: command_review}
    script_path: judge
    reviewer_id: fixture-reader
    model: fixture-model
required: [static, command]
`
		if err := os.WriteFile(filepath.Join(root, "weft-review.yaml"), []byte(policy), 0600); err != nil {
			t.Fatal(err)
		}
		write("Reviewed by the external command.\n")
		git(root, "add", "review.txt", "weft-review.yaml")
		git(root, "commit", "-m", "require command review")
		git(root, "push")
		out := ok("code", "review", "--project-id", project, "--release-id", release, "--code-files", `["review.txt","weft-review.yaml"]`, "--root", root, "--base-ref", "HEAD^", "--guidance", "Check release changes")
		var result struct {
			Evidence struct{ Slot, Summary, Disposition string }
		}
		if err := json.Unmarshal([]byte(out), &result); err != nil || result.Evidence.Slot != "command" || result.Evidence.Summary != "fake approval" || result.Evidence.Disposition != "approved" {
			t.Fatalf("missing external verdict: %s (%v)", out, err)
		}
		ok("releases", "update", "--release-id", release, "--status", "deployed")
		got := ok("releases", "get", "--release-id", release)
		var view releaseGetEnvelope
		if err := json.Unmarshal([]byte(got), &view); err != nil {
			t.Fatalf("decode releases get: %v\n%s", err, got)
		}
		if view.Status != "deployed" {
			t.Fatalf("release did not deploy: %s", got)
		}
		assertReleaseReviewerRows(t, root, release, view)
		return
	}
	readEvidence := func() string {
		t.Helper()
		db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(root, ".weft", "sdlc.db"))
		defer func() {
			if err := db.Close(); err != nil {
				t.Errorf("close db: %v", err)
			}
		}()
		var verdict, raw, id, commit string
		var count int
		var taskID *string
		if err := db.QueryRow(`SELECT r.id,r.task_id,r.verdict,r.evidence_json,
			json_extract(a.request_json,'$.head_commit'),json_array_length(a.request_json,'$.roster.files')
			FROM review_results r JOIN release_review_attempts a ON a.result_id=r.id
			WHERE r.release_id=? AND r.review_type='code' AND a.slot='static' ORDER BY a.sequence DESC LIMIT 1`, release).Scan(&id, &taskID, &verdict, &raw, &commit, &count); err != nil {
			t.Fatal(err)
		}
		var evidence struct {
			Version  int    `json:"evidence_version"`
			Complete bool   `json:"complete"`
			Project  string `json:"project_id"`
			Release  string `json:"release_id"`
			Slot     string
			Provider struct {
				ID string `json:"plugin_id"`
			}
		}
		if err := json.Unmarshal([]byte(raw), &evidence); err != nil {
			t.Fatal(err)
		}
		if verdict != "structural_precondition_passed" || taskID != nil || evidence.Version != 2 || !evidence.Complete || evidence.Slot != "static" || evidence.Provider.ID != "weft-local" || evidence.Project != project || evidence.Release != release || count != 1 || commit == "" {
			t.Fatalf("persisted local evidence invalid: verdict=%s task=%v %s", verdict, taskID, raw)
		}
		t.Logf("immutable evidence readback: id=%s verdict=%s evidence=%s", id, verdict, raw)
		return id
	}
	approve := func() {
		t.Helper()
		out, err := review(`["review.txt"]`)
		if err != nil {
			t.Fatal(err, out)
		}
		var envelope map[string]any
		if err := json.Unmarshal([]byte(out), &envelope); err != nil {
			t.Fatal(err, out)
		}
		if envelope["status"] != "approved" || envelope["provider"] != "weft-local" {
			t.Fatalf("local approval missing: %s", out)
		}
		readEvidence()
	}
	deployRefused("no release-scoped")
	write("password = \"hardcoded123\"\n")
	git(root, "add", "review.txt")
	git(root, "commit", "-m", "blocker")
	git(root, "push")
	out, err := review(`["review.txt"]`)
	if err != nil || !strings.Contains(out, "needs_revision") {
		t.Fatalf("static blocker passed: %v %s", err, out)
	}
	// The blocker is a CRITICAL Security finding, which audited deferral can
	// never admit, so the gate names that rule rather than the verdict.
	deployRefused("CRITICAL findings cannot be deferred")
	write("Harmless committed text again.\n")
	git(root, "add", "review.txt")
	git(root, "commit", "-m", "repair")
	git(root, "push")
	// MCP certifies the same project/release and writes immutable evidence.
	session := e2eutil.StartMCPWithBinary(t, binary, filepath.Join(root, ".weft", "sdlc.db"), root, "HOME="+home, "WEFT_HOME="+weftHome)
	catalog := session.Send("tools/list", map[string]any{})
	t.Logf("AFTER MCP tools/list: %s", catalog.Result)
	if catalog.Error != nil || !strings.Contains(string(catalog.Result), `"name":"code"`) {
		t.Fatalf("MCP code tool unavailable: %+v", catalog)
	}
	raw := session.CallTool("code", map[string]any{"action": "review", "project_id": project, "release_id": release, "code_files": `["review.txt"]`, "root": root, "guidance": "Complete fixture release file set"})
	t.Logf("AFTER MCP scoped code.review: %s", raw)
	reviewed := e2eutil.ParseToolResult(t, raw)
	if reviewed.IsError || len(reviewed.Content) == 0 || !strings.Contains(reviewed.Content[0].Text, `"provider":"weft-local"`) {
		t.Fatalf("MCP scoped review failed: %s", raw)
	}
	mcpID := readEvidence()
	if err := session.CloseAndReap(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	approve()
	if cliID := readEvidence(); cliID == mcpID {
		t.Fatal("CLI scoped review did not append a new terminal row")
	}
	// Failed loading publishes an incomplete marker newer than the valid approval.
	out, err = review(`["missing.txt"]`)
	if err == nil {
		t.Fatalf("missing file counted as complete: %s", out)
	}
	deployRefused("escalate")
	approve()
	write("Next committed tree.\n")
	git(root, "add", "review.txt")
	git(root, "commit", "-m", "next")
	git(root, "push")
	deployRefused("commit/root mismatch")
	approve()
	ok("releases", "update", "--release-id", release, "--status", "deployed")
	got := ok("releases", "get", "--release-id", release)
	if !strings.Contains(got, "deployed") {
		t.Fatalf("release did not deploy: %s", got)
	}
	// CLI subprocesses are awaited by Run; MCP is closed and reaped explicitly.
}

// Install the real stdio provider and use the offline reviewer as its confined script.
func installCommandReviewer(t *testing.T, home string) string {
	t.Helper()
	repo := e2eutil.FindRepoRoot()
	dir := filepath.Join(home, ".weft", "plugins", "command-reviewer")
	bin := filepath.Join(dir, "bin")
	provider := filepath.Join(bin, "user", "command-reviewer", "command_review")
	if err := os.MkdirAll(filepath.Dir(provider), 0700); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(repo, "examples", "command-reviewer", "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plugin.Close() }()
	if err := plugin.WriteFile("plugin.yaml", manifest, 0600); err != nil {
		t.Fatal(err)
	}
	for path, pkg := range map[string]string{
		provider:                    "./examples/command-reviewer",
		filepath.Join(bin, "judge"): "./examples/command-reviewer/testdata/fake-cli",
	} {
		cmd := exec.Command("go", "build", "-o", path, pkg)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v %s", pkg, err, out)
		}
	}
	return bin
}

// releaseReviewerRow is one Version 2 reviewer slot as releases get renders it.
type releaseReviewerRow struct {
	Slot        string `json:"slot"`
	ReviewerID  string `json:"reviewer_id"`
	Model       string `json:"model"`
	TrustKind   string `json:"trust_kind"`
	Disposition string `json:"disposition"`
	Complete    bool   `json:"complete"`
}

type releaseCodeReviewView struct {
	Version2          []releaseReviewerRow `json:"version2"`
	Version2Available bool                 `json:"version2_available"`
	Version1          struct {
		Present bool `json:"present"`
	} `json:"version1"`
}

type releaseGetEnvelope struct {
	Status     string                `json:"status"`
	CodeReview releaseCodeReviewView `json:"code_review"`
}

// assertReleaseReviewerRows asserts, after the deploy, that releases get reports
// both per-reviewer rows (static then command) and the recorded release_shipped
// decision. The recording ORDER and the decision row are store facts the view
// does not expose, so they are read through the read-only DB opener.
func assertReleaseReviewerRows(t *testing.T, root, release string, view releaseGetEnvelope) {
	t.Helper()
	if !view.CodeReview.Version2Available {
		t.Fatalf("version 2 reviewer rows unavailable: %+v", view.CodeReview)
	}
	if got := len(view.CodeReview.Version2); got != 2 {
		t.Fatalf("per-reviewer rows=%d want 2: %+v", got, view.CodeReview.Version2)
	}
	bySlot := make(map[string]releaseReviewerRow, len(view.CodeReview.Version2))
	for _, row := range view.CodeReview.Version2 {
		bySlot[row.Slot] = row
	}
	static, ok := bySlot["static"]
	if !ok {
		t.Fatalf("static reviewer row absent: %+v", view.CodeReview.Version2)
	}
	command, ok := bySlot["command"]
	if !ok {
		t.Fatalf("command reviewer row absent: %+v", view.CodeReview.Version2)
	}
	if static.Disposition != "structural_precondition_passed" || !static.Complete || static.TrustKind != "deterministic" {
		t.Fatalf("static reviewer row wrong: %+v", static)
	}
	if command.Disposition != "approved" || !command.Complete || command.TrustKind != "external" || command.ReviewerID != "fixture-reader" || command.Model != "fixture-model" {
		t.Fatalf("command reviewer row wrong: %+v", command)
	}
	if view.CodeReview.Version1.Present {
		t.Fatalf("version 1 evidence unexpectedly present beside version 2 rows")
	}

	db := e2eutil.OpenCapstoneDBReadOnly(t, filepath.Join(root, ".weft", "sdlc.db"))
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close db: %v", err)
		}
	}()
	readAttempt := func(slot string) (int64, string) {
		t.Helper()
		var sequence int64
		var resultID string
		if err := db.QueryRow(`SELECT sequence,result_id FROM release_review_attempts
			WHERE release_id=? AND slot=? AND state='finalized' ORDER BY sequence DESC LIMIT 1`, release, slot).Scan(&sequence, &resultID); err != nil {
			t.Fatalf("read %s attempt: %v", slot, err)
		}
		return sequence, resultID
	}
	staticSeq, staticID := readAttempt("static")
	commandSeq, commandID := readAttempt("command")
	if staticID == "" || commandID == "" || staticSeq >= commandSeq {
		t.Fatalf("recording order wrong: static seq=%d id=%s, command seq=%d id=%s", staticSeq, staticID, commandSeq, commandID)
	}

	var outcome, selected string
	if err := db.QueryRow(`SELECT outcome,selected_result_ids FROM release_review_decisions
		WHERE release_id=? ORDER BY sequence DESC LIMIT 1`, release).Scan(&outcome, &selected); err != nil {
		t.Fatalf("read release_shipped decision: %v", err)
	}
	var ids []string
	if err := json.Unmarshal([]byte(selected), &ids); err != nil {
		t.Fatalf("decode selected_result_ids %q: %v", selected, err)
	}
	if outcome != "approved" || !slices.Contains(ids, staticID) || !slices.Contains(ids, commandID) {
		t.Fatalf("release_shipped decision: outcome=%s selected=%v want approved with static=%s command=%s", outcome, ids, staticID, commandID)
	}
}
