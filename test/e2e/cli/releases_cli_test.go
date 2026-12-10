package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_ReleasesCreate(t *testing.T) {
	db := e2eutil.TestDB(t)
	// Create a project first (releases need a project).
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Release Test Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// Create a release. An earlier refactor moved `weft releases create` to
	// the CLI plugin proxy which emits JSON from the weft-local releases tool.
	// The legacy "ID:        <value>" tabwriter line was retired with the
	// static cobra commands.
	stdout, _, err := e2eutil.RunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0.0")
	if err != nil {
		t.Fatalf("create release: %v", err)
	}
	if !strings.Contains(stdout, "v1.0.0") {
		t.Errorf("output should contain release name, got: %q", stdout)
	}
	if !strings.Contains(stdout, `"id":"`) {
		t.Errorf("output should contain JSON id field, got: %q", stdout)
	}
}

func TestCLI_ReleasesList(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "List Releases Project")
	projectID := e2eutil.ExtractID(t, projOut)

	_, _, _ = e2eutil.RunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0.0")
	_, _, _ = e2eutil.RunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v2.0.0")

	stdout, _, err := e2eutil.RunCLI(t, db, "releases", "list", "--project-id", projectID)
	if err != nil {
		t.Fatalf("list releases: %v", err)
	}
	if !strings.Contains(stdout, "v1.0.0") {
		t.Errorf("list should contain v1.0.0, got: %q", stdout)
	}
	if !strings.Contains(stdout, "v2.0.0") {
		t.Errorf("list should contain v2.0.0, got: %q", stdout)
	}
}

func TestCLI_ReleasesGet(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Get Release Project")
	projectID := e2eutil.ExtractID(t, projOut)

	createOut := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0.0", "--description", "First release")
	releaseID := e2eutil.ExtractID(t, createOut)

	stdout, _, err := e2eutil.RunCLI(t, db, "releases", "get", releaseID)
	if err != nil {
		t.Fatalf("get release: %v", err)
	}
	if !strings.Contains(stdout, "v1.0.0") {
		t.Errorf("get should show name, got: %q", stdout)
	}
	if !strings.Contains(stdout, "First release") {
		t.Errorf("get should show description, got: %q", stdout)
	}
}

func TestCLI_ReleasesUpdate(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Update Release Project")
	projectID := e2eutil.ExtractID(t, projOut)

	createOut := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0.0", "--description", "Original")
	releaseID := e2eutil.ExtractID(t, createOut)

	// NOTE: This test exercises field preservation across update. Gated
	// status transitions are covered in storage_handler_release_deploy_gate_test.go.
	stdout, _, err := e2eutil.RunCLI(t, db, "releases", "update", releaseID, "--status", "cancelled")
	if err != nil {
		t.Fatalf("update release: %v", err)
	}
	if !strings.Contains(stdout, "cancelled") {
		t.Errorf("should show updated status, got: %q", stdout)
	}
	// Verify name preserved.
	if !strings.Contains(stdout, "v1.0.0") {
		t.Errorf("should preserve name, got: %q", stdout)
	}
	// Verify description preserved.
	if !strings.Contains(stdout, "Original") {
		t.Errorf("should preserve description, got: %q", stdout)
	}
}

func TestCLI_ReleasesDeployGateForInProcessUpdate(t *testing.T) {
	db := e2eutil.TestDB(t)
	root := cleanPushedGitDirForReleaseGate(t)
	projOut := e2eutil.MustRunCLIInDir(t, db, root, "projects", "create", "--name", "Deploy Gate Project")
	projectID := e2eutil.ExtractID(t, projOut)

	// The deploy gate resolves the release's repo: label against the basename
	// of the git worktree containing the operator's cwd, and refuses when it
	// cannot. The release must therefore declare the checkout it deploys from.
	relOut := e2eutil.MustRunCLIInDir(t, db, root, "releases", "create",
		"--project-id", projectID, "--name", "v1.0.0",
		"--labels", "repo:"+filepath.Base(root))
	releaseID := e2eutil.ExtractID(t, relOut)

	taskOut := e2eutil.MustRunCLIInDir(t, db, root, "tasks", "create",
		"--project-id", projectID,
		"--release-id", releaseID,
		"--name", "Release deploy gate task",
		"--description", "Exercise release deploy gate from the CLI.",
		"--acceptance-criteria", "The release has a completed task before deploy.",
		"--priority", "medium",
	)
	taskID := e2eutil.ExtractID(t, taskOut)

	if _, stderr, err := e2eutil.RunCLIInDir(t, db, root, "releases", "update", releaseID, "--status", "in_progress"); err != nil {
		t.Fatalf("planned->in_progress: %v\nstderr: %s", err, stderr)
	}
	if _, stderr, err := e2eutil.RunCLIInDir(t, db, root, "tasks", "claim", taskID, "--agent-id", "release-gate-cli"); err != nil {
		t.Fatalf("claim task: %v\nstderr: %s", err, stderr)
	}
	if _, stderr, err := e2eutil.RunCLIInDir(t, db, root, "tasks", "log_progress", taskID, "--agent-id", "release-gate-cli", "--percentage", "50", "--notes", "release gate work"); err != nil {
		t.Fatalf("log task progress: %v\nstderr: %s", err, stderr)
	}
	if _, stderr, err := e2eutil.RunCLIInDir(t, db, root, "tasks", "update", taskID, "--status", "in_progress", "--agent-id", "release-gate-cli"); err != nil {
		t.Fatalf("enter work: %v\nstderr: %s", err, stderr)
	}
	if _, stderr, err := e2eutil.RunCLIInDir(t, db, root, "tasks", "complete", taskID, "--agent-id", "release-gate-cli", "--summary", "release gate task complete"); err != nil {
		t.Fatalf("complete task: %v\nstderr: %s", err, stderr)
	}

	stdout, stderr, err := e2eutil.RunCLIInDir(t, db, root, "releases", "update", releaseID, "--status", "deployed")
	if err == nil {
		t.Fatal("deploy without release-scoped code review should fail")
	}
	msg := strings.ToLower(stdout + stderr + err.Error())
	if !strings.Contains(msg, "code_review") && !strings.Contains(msg, "code-review") && !strings.Contains(msg, "code review") {
		t.Fatalf("missing-review failure should reference code review, got stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}
	if !strings.Contains(msg, "release_shipped") && !strings.Contains(msg, "gate") {
		t.Fatalf("missing-review failure should reference the release gate, got stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	stdout, stderr, err = e2eutil.RunCLIInDir(t, db, root, "releases", "update", releaseID, "--status", "deployed", "--force")
	if err == nil {
		t.Fatal("bare force deploy should fail")
	}
	if !strings.Contains(strings.ToLower(stdout+stderr+err.Error()), "allow_skip_code_review") {
		t.Fatalf("bare-force failure should point at allow_skip_code_review, got stdout=%q stderr=%q err=%v", stdout, stderr, err)
	}

	stdout, stderr, err = e2eutil.RunCLIInDir(t, db, root, "releases", "update", releaseID,
		"--status", "deployed",
		"--allow-skip-code-review",
		"--operator", "release-gate-cli",
		"--bypass-reason", "e2e fixture has no code-review pipeline",
	)
	if err != nil {
		t.Fatalf("explicit code-review bypass should deploy: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	if !strings.Contains(stdout, "deployed") {
		t.Fatalf("deploy bypass output should contain deployed status, got: %q", stdout)
	}
}

func cleanPushedGitDirForReleaseGate(t *testing.T) string {
	t.Helper()
	remote := t.TempDir()
	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v %s", err, out)
	}

	local := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = local
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "--initial-branch=main")
	run("config", "user.email", "t@t.test")
	run("config", "user.name", "tester")
	weftDir := filepath.Join(local, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatalf("create .weft dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"basic"}`), 0o644); err != nil {
		t.Fatalf("write .weft config: %v", err)
	}
	run("add", ".weft/config.json")
	run("commit", "-m", "init")
	run("remote", "add", "origin", remote)
	run("push", "-u", "origin", "main")
	return local
}

func TestCLI_ReleasesDelete(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Delete Release Project")
	projectID := e2eutil.ExtractID(t, projOut)

	createOut := e2eutil.MustRunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0.0")
	releaseID := e2eutil.ExtractID(t, createOut)

	stdout, _, err := e2eutil.RunCLI(t, db, "releases", "delete", releaseID)
	if err != nil {
		t.Fatalf("delete release: %v", err)
	}
	if !strings.Contains(stdout, "deleted") {
		t.Errorf("should confirm deletion, got: %q", stdout)
	}

	// Verify gone.
	_, stderr, err := e2eutil.RunCLI(t, db, "releases", "get", releaseID)
	if err == nil {
		t.Fatal("get deleted release should fail")
	}
	if !strings.Contains(stderr, "not found") {
		t.Errorf("stderr should mention not found, got: %q", stderr)
	}
}

func TestCLI_ReleasesCreateDuplicate(t *testing.T) {
	db := e2eutil.TestDB(t)
	projOut := e2eutil.MustRunCLI(t, db, "projects", "create", "--name", "Dup Release Project")
	projectID := e2eutil.ExtractID(t, projOut)

	_, _, _ = e2eutil.RunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0.0")

	_, _, err := e2eutil.RunCLI(t, db, "releases", "create", "--project-id", projectID, "--name", "v1.0.0")
	if err == nil {
		t.Fatal("duplicate release name should fail")
	}
}
