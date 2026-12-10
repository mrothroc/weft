package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/process"
)

func TestWorkflowShow_PrintsDiskFile(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	// Create .weft/workflows/default.yaml with valid custom content.
	workflowsDir := filepath.Join(tmpDir, ".weft", "workflows")
	if err := os.MkdirAll(workflowsDir, 0755); err != nil {
		t.Fatal(err)
	}
	customContent, err := defaultWorkflowYAML(tmpDir, nil)
	if err != nil {
		t.Fatalf("defaultWorkflowYAML: %v", err)
	}
	customContent = append([]byte("# custom workflow\n"), customContent...)
	if err := os.WriteFile(filepath.Join(workflowsDir, "default.yaml"), []byte(customContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Also create .git so findProjectRoot finds this directory.
	if err := os.MkdirAll(filepath.Join(tmpDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runWorkflowShow(cmd, nil); err != nil {
		t.Fatalf("runWorkflowShow failed: %v", err)
	}

	if buf.String() != string(customContent) {
		t.Errorf("expected custom content, got: %s", buf.String())
	}
}

func TestWorkflowShow_ProcessYAMLTakesPrecedenceAndIsValidated(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(origDir); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	})

	if err := os.MkdirAll(filepath.Join(tmpDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpDir, ".weft", "workflows"), 0755); err != nil {
		t.Fatal(err)
	}
	base, err := defaultWorkflowYAML(tmpDir, nil)
	if err != nil {
		t.Fatalf("defaultWorkflowYAML: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, ".weft", "workflows", "default.yaml"), append([]byte("# lower priority\n"), base...), 0644); err != nil {
		t.Fatal(err)
	}
	// Provider metadata is valid at tier 2; tier 1 requires empty declarations.
	var project map[string]any
	if err := yaml.Unmarshal(base, &project); err != nil {
		t.Fatal(err)
	}
	for name := range project["gates"].(map[string]any) {
		project["gates"].(map[string]any)[name] = map[string]any{}
	}
	projectYAML, err := yaml.Marshal(project)
	if err != nil {
		t.Fatal(err)
	}
	custom := append([]byte("# active process.yaml\n"), projectYAML...)
	if err := os.WriteFile(filepath.Join(tmpDir, ".weft", "process.yaml"), custom, 0644); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runWorkflowShow(cmd, nil); err != nil {
		t.Fatalf("runWorkflowShow failed: %v", err)
	}
	if got := buf.String(); got != string(custom) {
		t.Fatalf("workflow show printed wrong source:\n%s", got)
	}

	if err := os.WriteFile(filepath.Join(tmpDir, ".weft", "process.yaml"), []byte("process: [invalid"), 0644); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := runWorkflowShow(cmd, nil); err == nil {
		t.Fatal("runWorkflowShow accepted malformed .weft/process.yaml")
	}
	if buf.Len() != 0 {
		t.Fatalf("runWorkflowShow printed fallback after invalid process.yaml: %q", buf.String())
	}
}

func TestWorkflowShow_FallsBackToEmbedded(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	// Create .git so findProjectRoot finds this directory, but no .weft/.
	if err := os.MkdirAll(filepath.Join(tmpDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runWorkflowShow(cmd, nil); err != nil {
		t.Fatalf("runWorkflowShow failed: %v", err)
	}

	want := readRepoFile(t, repoRelative(t, "sdlc-contract", "workflows", "software-engineering.yaml"))
	if buf.String() != string(want) {
		t.Fatal("plain workflow show must preserve the canonical YAML, including its gate bodies")
	}
}

func TestWorkflowShow_ProjectRoundTrip(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := t.TempDir()
	t.Chdir(root)
	for _, dir := range []string{".git", ".weft"} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}

	cmd := &cobra.Command{Use: "show", RunE: runWorkflowShow}
	// Register the flag in the fixture so the base handler still reaches the loader check.
	cmd.Flags().Bool("project", false, "")
	cmd.SetArgs([]string{"--project"})
	var stdout, stderr strings.Builder
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("workflow show --project: %v\n%s", err, &stderr)
	}

	const stage = "  - name: in_progress\n    executor_action: implement\n"
	if strings.Count(stdout.String(), stage) != 1 {
		t.Fatal("expected one in_progress implementation stage in stdout")
	}
	const model = "example-model"
	edited := strings.Replace(stdout.String(), stage, stage+"    execution:\n      model: "+model+"\n", 1)
	path := filepath.Join(root, ".weft", "process.yaml")
	if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := process.LoadProjectWorkflowFile(root)
	if err != nil {
		t.Fatalf("load edited workflow show output: %v", err)
	}
	if file == nil || file.Tier != 1 {
		t.Fatalf("expected a tier-1 workflow, got %+v", file)
	}
	execution := file.Definition.States["in_progress"].Execution
	if execution == nil || !execution.ModelSet || execution.Model != model {
		t.Fatalf("in_progress execution = %+v, want explicit model %q", execution, model)
	}
}

func TestWorkflowShow_OutputIsValidYAML(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	// Create .git so findProjectRoot finds this directory.
	if err := os.MkdirAll(filepath.Join(tmpDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{}
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runWorkflowShow(cmd, nil); err != nil {
		t.Fatalf("runWorkflowShow failed: %v", err)
	}

	var parsed map[string]interface{}
	if err := yaml.Unmarshal([]byte(buf.String()), &parsed); err != nil {
		t.Fatalf("output is not valid YAML: %v", err)
	}
	if _, ok := parsed["process"]; !ok {
		t.Error("expected 'process' key in YAML output")
	}
}

func TestWorkflowReset_Force(t *testing.T) {
	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	// Create .git and .weft/workflows/ with a customized file.
	if err := os.MkdirAll(filepath.Join(tmpDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	workflowsDir := filepath.Join(tmpDir, ".weft", "workflows")
	if err := os.MkdirAll(workflowsDir, 0755); err != nil {
		t.Fatal(err)
	}
	workflowPath := filepath.Join(workflowsDir, "default.yaml")
	if err := os.WriteFile(workflowPath, []byte("# customized\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{}
	cmd.Flags().Bool("force", true, "")
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runWorkflowReset(cmd, nil); err != nil {
		t.Fatalf("runWorkflowReset failed: %v", err)
	}

	// Verify the file was overwritten with the bundled default workflow.
	data, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatalf("failed to read reset workflow: %v", err)
	}
	want, err := defaultWorkflowYAML(tmpDir, nil)
	if err != nil {
		t.Fatalf("defaultWorkflowYAML failed: %v", err)
	}
	if string(data) != string(defaultWorkflowFile(want)) {
		t.Error("reset did not restore the guidance header plus the bundled default")
	}

	if !strings.Contains(buf.String(), "Workflow reset to embedded default") {
		t.Errorf("expected reset confirmation, got: %s", buf.String())
	}
}

func TestWorkflowReset_WithoutForce_WarnsOnCustomized(t *testing.T) {
	tmpDir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(origDir)

	// Create .git and customized workflow.
	if err := os.MkdirAll(filepath.Join(tmpDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	workflowsDir := filepath.Join(tmpDir, ".weft", "workflows")
	if err := os.MkdirAll(workflowsDir, 0755); err != nil {
		t.Fatal(err)
	}
	workflowPath := filepath.Join(workflowsDir, "default.yaml")
	if err := os.WriteFile(workflowPath, []byte("# customized\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{}
	cmd.Flags().Bool("force", false, "")
	buf := new(strings.Builder)
	cmd.SetOut(buf)
	if err := runWorkflowReset(cmd, nil); err != nil {
		t.Fatalf("runWorkflowReset failed: %v", err)
	}

	// The customized file should NOT be overwritten.
	data, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "# customized\n" {
		t.Error("file was overwritten without --force")
	}

	if !strings.Contains(buf.String(), "--force") {
		t.Errorf("expected warning about --force, got: %s", buf.String())
	}
}

func TestWorkflowShow_RejectsOnlyTierOneGateBodies(t *testing.T) {
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := t.TempDir()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Chdir(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	for _, dir := range []string{".git", ".weft/workflows"} {
		if err = os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	data := []byte(`process: {name: custom}
initial: pending
states:
  - name: pending
  - name: done
    terminal: true
    terminal_kind: success
transitions:
  - from: pending
    to: [done]
gates:
  verification:
    timeout: 60s
`)
	lower := filepath.Join(root, ".weft/workflows/default.yaml")
	if err = os.WriteFile(lower, data, 0644); err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	var out strings.Builder
	cmd.SetOut(&out)
	if err = runWorkflowShow(cmd, nil); err != nil {
		t.Fatalf("tier 2: %v", err)
	}
	if out.String() != string(data) {
		t.Fatal("tier 2 output changed")
	}
	if err = os.WriteFile(filepath.Join(root, ".weft/process.yaml"), data, 0644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = runWorkflowShow(cmd, nil)
	if err == nil || !strings.Contains(err.Error(), "unsupported declarative configuration (timeout)") {
		t.Fatalf("tier 1: %v", err)
	}
	if out.Len() != 0 {
		t.Fatal("printed rejected workflow or fallback")
	}
}

// An anchor defined inside a gate body that --project empties must survive at
// its first alias, or the emitted YAML would reference an anchor it no longer
// defines.
func TestWorkflowShow_ProjectKeepsAnchorsUsedOutsideGates(t *testing.T) {
	source := []byte("gates:\n  acceptance_check: &shared\n    threshold: 1\nshared_settings: *shared\nmore_settings: *shared\n")
	cmd := &cobra.Command{}
	var stdout strings.Builder
	cmd.SetOut(&stdout)
	gates := map[string]process.GateConfig{"acceptance_check": {}}
	if err := writeWorkflowShow(cmd, source, gates, true); err != nil {
		t.Fatalf("writeWorkflowShow: %v", err)
	}
	var got struct {
		Gates          map[string]map[string]any `yaml:"gates"`
		SharedSettings map[string]any            `yaml:"shared_settings"`
		MoreSettings   map[string]any            `yaml:"more_settings"`
	}
	if err := yaml.Unmarshal([]byte(stdout.String()), &got); err != nil {
		t.Fatalf("project output is not valid YAML: %v\n%s", err, stdout.String())
	}
	if body, ok := got.Gates["acceptance_check"]; !ok || len(body) != 0 {
		t.Fatalf("gate body = %v, want an empty declaration", got.Gates)
	}
	// Every alias, not only the first, must still resolve.
	if got.SharedSettings["threshold"] != 1 || got.MoreSettings["threshold"] != 1 {
		t.Fatalf("shared_settings = %v, more_settings = %v, want the anchored value kept at both aliases\n%s",
			got.SharedSettings, got.MoreSettings, stdout.String())
	}
	t.Logf("project output:\n%s", stdout.String())
}
