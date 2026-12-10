package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// runCLIInProject runs the weft binary with WEFT_DB set and CWD set to a project root
// that has a .weft directory (so findProjectRoot finds it).
func runCLIInProject(t *testing.T, projectRoot, dbPath string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := buildCmd(t, projectRoot, dbPath, args...)
	// Set the working directory to the project root so findProjectRoot works.
	cmd.Dir = projectRoot

	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func mustRunCLIInProject(t *testing.T, projectRoot, dbPath string, args ...string) string {
	t.Helper()
	stdout, stderr, err := runCLIInProject(t, projectRoot, dbPath, args...)
	e2eutil.RequireCommandSuccess(t, append([]string{e2eutil.HeadBinary(t, "mustRunCLIInProject")}, args...), stdout, stderr, err)
	return stdout
}

// buildCmd creates an exec.Cmd for the weft binary with WEFT_DB set.
//
// Uses buildTestEnv to isolate HOME → projectRoot so the test does not
// leak the developer's real session.json (which would resolve mode=cloud
// and skip the local-storage plugin owner that this suite needs since
// an earlier change made `projects` route through App init).
func buildCmd(t *testing.T, projectRoot, dbPath string, args ...string) *exec.Cmd {
	t.Helper()
	e2eutil.MarkProjectInitialized(t, projectRoot)
	cmd := exec.Command(e2eutil.HeadBinary(t, "buildCmd"), args...)
	cmd.Env = e2eutil.BuildTestEnv(projectRoot, dbPath,
		"WEFT_API_URL=",
		"WEFT_API_TOKEN=",
		"WEFT_AUTH_TOKEN=",
		"WEFT_API_KEY=",
		"WEFT_MODE=",
	)
	return cmd
}

func TestCLI_ConfigListDefaults(t *testing.T) {
	// Use a fresh temp dir as project root.
	projectRoot := t.TempDir()
	// Create .weft dir so findProjectRoot finds it.
	_ = os.MkdirAll(filepath.Join(projectRoot, ".weft"), 0o755)
	dbPath := filepath.Join(projectRoot, ".weft", "test.db")

	stdout, _, err := runCLIInProject(t, projectRoot, dbPath, "config", "list")
	if err != nil {
		t.Fatalf("config list failed: %v", err)
	}
	if !strings.Contains(stdout, "export.enabled=false") {
		t.Errorf("config list should show export.enabled=false, got: %q", stdout)
	}
}

func TestCLI_ConfigGetSet(t *testing.T) {
	projectRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(projectRoot, ".weft"), 0o755)
	dbPath := filepath.Join(projectRoot, ".weft", "test.db")

	// Get default.
	stdout, _, err := runCLIInProject(t, projectRoot, dbPath, "config", "get", "export.enabled")
	if err != nil {
		t.Fatalf("config get failed: %v", err)
	}
	if !strings.Contains(stdout, "false") {
		t.Errorf("default export.enabled should be false, got: %q", stdout)
	}

	// Set to true.
	stdout, _, err = runCLIInProject(t, projectRoot, dbPath, "config", "set", "export.enabled", "true")
	if err != nil {
		t.Fatalf("config set failed: %v", err)
	}
	if !strings.Contains(stdout, "true") {
		t.Errorf("config set output should confirm true, got: %q", stdout)
	}

	// Get should now return true.
	stdout, _, err = runCLIInProject(t, projectRoot, dbPath, "config", "get", "export.enabled")
	if err != nil {
		t.Fatalf("config get after set failed: %v", err)
	}
	if !strings.Contains(stdout, "true") {
		t.Errorf("export.enabled should be true after set, got: %q", stdout)
	}

	// Verify config file was created.
	configPath := filepath.Join(projectRoot, ".weft", "config.json")
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("config.json should exist: %v", err)
	}
}

func TestCLI_ExportCreatesJSONOnCreate(t *testing.T) {
	projectRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(projectRoot, ".weft"), 0o755)
	dbPath := filepath.Join(projectRoot, ".weft", "test.db")

	// Enable export.
	_, _, err := runCLIInProject(t, projectRoot, dbPath, "config", "set", "export.enabled", "true")
	if err != nil {
		t.Fatalf("config set failed: %v", err)
	}

	// Create a project.
	createOut := mustRunCLIInProject(t, projectRoot, dbPath, "projects", "create", "--name", "Export Test", "--description", "Testing export")
	id := e2eutil.ExtractID(t, createOut)

	// Verify JSON file exists.
	exportPath := filepath.Join(projectRoot, ".weft", "projects", id+".json")
	content, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatalf("export JSON should exist after create: %v", err)
	}

	// Verify JSON content.
	var project map[string]any
	if err := json.Unmarshal(content, &project); err != nil {
		t.Fatalf("invalid JSON in export: %v", err)
	}
	if project["name"] != "Export Test" {
		t.Errorf("exported Name = %v, want %q", project["name"], "Export Test")
	}
	if project["description"] != "Testing export" {
		t.Errorf("exported Description = %v, want %q", project["description"], "Testing export")
	}
}

func TestCLI_ExportUpdatesJSONOnUpdate(t *testing.T) {
	projectRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(projectRoot, ".weft"), 0o755)
	dbPath := filepath.Join(projectRoot, ".weft", "test.db")

	// Enable export.
	_, _, _ = runCLIInProject(t, projectRoot, dbPath, "config", "set", "export.enabled", "true")

	// Create.
	createOut := mustRunCLIInProject(t, projectRoot, dbPath, "projects", "create", "--name", "Before Update")
	id := e2eutil.ExtractID(t, createOut)

	// Update.
	_, _, err := runCLIInProject(t, projectRoot, dbPath, "projects", "update", id, "--name", "After Update")
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}

	// Verify JSON reflects update.
	exportPath := filepath.Join(projectRoot, ".weft", "projects", id+".json")
	content, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatalf("export JSON should exist after update: %v", err)
	}

	var project map[string]any
	if err := json.Unmarshal(content, &project); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	if project["name"] != "After Update" {
		t.Errorf("exported Name = %v, want %q", project["name"], "After Update")
	}
}

func TestCLI_ExportRemovesJSONOnDelete(t *testing.T) {
	projectRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(projectRoot, ".weft"), 0o755)
	dbPath := filepath.Join(projectRoot, ".weft", "test.db")

	// Enable export.
	_, _, _ = runCLIInProject(t, projectRoot, dbPath, "config", "set", "export.enabled", "true")

	// Create.
	createOut := mustRunCLIInProject(t, projectRoot, dbPath, "projects", "create", "--name", "Delete Export Test")
	id := e2eutil.ExtractID(t, createOut)

	// Verify file exists.
	exportPath := filepath.Join(projectRoot, ".weft", "projects", id+".json")
	if _, err := os.Stat(exportPath); err != nil {
		t.Fatalf("export file should exist after create: %v", err)
	}

	// Delete.
	_, _, err := runCLIInProject(t, projectRoot, dbPath, "projects", "delete", id)
	if err != nil {
		t.Fatalf("delete failed: %v", err)
	}

	// Verify file is gone.
	if _, err := os.Stat(exportPath); !os.IsNotExist(err) {
		t.Errorf("export file should be removed after delete, got err=%v", err)
	}
}

func TestCLI_ExportDisabledByDefault(t *testing.T) {
	projectRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(projectRoot, ".weft"), 0o755)
	dbPath := filepath.Join(projectRoot, ".weft", "test.db")

	// Do NOT enable export. Create a project.
	createOut := mustRunCLIInProject(t, projectRoot, dbPath, "projects", "create", "--name", "No Export")
	id := e2eutil.ExtractID(t, createOut)

	// Verify NO export file exists.
	exportPath := filepath.Join(projectRoot, ".weft", "projects", id+".json")
	if _, err := os.Stat(exportPath); !os.IsNotExist(err) {
		t.Errorf("export file should NOT exist when export is disabled, got err=%v", err)
	}
}
