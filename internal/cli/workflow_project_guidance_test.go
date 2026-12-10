package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/core/process"
)

// The guidance names the command and the reason: plain show output carries
// full gate bodies that tier-1 .weft/process.yaml loading refuses.
func TestWorkflowProjectGuidanceNamesCommandAndReason(t *testing.T) {
	for _, want := range []string{"weft workflow show --project", ".weft/process.yaml", "tier-1", "gate bodies"} {
		if !strings.Contains(workflowProjectGuidance, want) {
			t.Errorf("guidance %q lacks %q", workflowProjectGuidance, want)
		}
	}
}

func TestWorkflowShowHelpGivesProjectGuidance(t *testing.T) {
	if !strings.Contains(workflowShowCmd.Long, workflowProjectGuidance) {
		t.Fatalf("weft workflow show --help lacks the --project guidance:\n%s", workflowShowCmd.Long)
	}
}

// One source: the header written into default.yaml is the same guidance as the
// help text, only comment-wrapped.
func TestDefaultWorkflowHeaderMatchesHelpGuidance(t *testing.T) {
	header := string(defaultWorkflowFile(nil))
	if header == "" {
		t.Fatal("default workflow header is empty")
	}
	var words []string
	for _, line := range strings.Split(strings.TrimSuffix(header, "\n"), "\n") {
		text, ok := strings.CutPrefix(line, "#")
		if !ok {
			t.Fatalf("header line %q is not a YAML comment", line)
		}
		words = append(words, strings.Fields(text)...)
	}
	if got := strings.Join(words, " "); !strings.Contains(got, workflowProjectGuidance) {
		t.Fatalf("header text %q does not carry the help guidance %q", got, workflowProjectGuidance)
	}
}

func TestInitDefaultWorkflowCarriesProjectGuidance(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	cmd := &cobra.Command{}
	cmd.SetOut(new(strings.Builder))
	if err := runInit(cmd, nil); err != nil {
		t.Fatalf("runInit: %v", err)
	}
	written, err := os.ReadFile(filepath.Join(root, ".weft", "workflows", "default.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	bundled, err := defaultWorkflowYAML(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	header := string(defaultWorkflowFile(nil))
	if !strings.HasPrefix(string(written), header) || strings.TrimPrefix(string(written), header) != string(bundled) {
		t.Fatal("init's default.yaml is not the guidance header followed by the exact bundled workflow")
	}
	if !strings.Contains(string(written), "weft workflow show --project") {
		t.Fatal("init's default.yaml does not mention weft workflow show --project")
	}
	file, err := process.LoadProjectWorkflowFile(root)
	if err != nil || file == nil || file.Tier != 2 {
		t.Fatalf("header broke tier-2 loading: file %+v, err %v", file, err)
	}
}

// Plain show without a project workflow file still prints the bundled bytes.
func TestWorkflowShowPlainOutputUnchangedWithoutProjectFile(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatal(err)
	}
	bundled, err := defaultWorkflowYAML(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := &cobra.Command{}
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.Flags().Bool("project", false, "")
	if err := runWorkflowShow(cmd, nil); err != nil {
		t.Fatal(err)
	}
	if out.String() != string(bundled) {
		t.Fatal("plain weft workflow show output changed")
	}
}

// A header must not make an untouched default.yaml look customized to reset.
func TestWorkflowResetCustomizationIgnoresGuidanceHeader(t *testing.T) {
	bundled := []byte("process:\n  name: fixture\n")
	for _, tc := range []struct {
		name     string
		existing []byte
		pristine bool
	}{
		{"current init output", defaultWorkflowFile(bundled), true},
		{"legacy pre-header copy", bundled, true},
		{"edited body", append(defaultWorkflowFile(bundled), "# edited\n"...), false},
		{"header only", defaultWorkflowFile(nil), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pristineDefaultWorkflow(tc.existing, bundled); got != tc.pristine {
				t.Fatalf("pristineDefaultWorkflow = %v, want %v", got, tc.pristine)
			}
		})
	}
}

// End to end: reset after init, and reset over a legacy pre-header copy, both
// proceed without --force and leave the current header plus bundled bytes.
func TestWorkflowResetWithoutForceAcceptsUntouchedDefault(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "init output", true: "legacy copy"}[legacy], func(t *testing.T) {
			root := t.TempDir()
			t.Chdir(root)
			initCmd := &cobra.Command{}
			initCmd.SetOut(new(strings.Builder))
			if err := runInit(initCmd, nil); err != nil {
				t.Fatalf("runInit: %v", err)
			}
			bundled, err := defaultWorkflowYAML(root, nil)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, ".weft", "workflows", "default.yaml")
			if legacy {
				if err := os.WriteFile(path, bundled, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cmd := &cobra.Command{}
			cmd.Flags().Bool("force", false, "")
			var out strings.Builder
			cmd.SetOut(&out)
			if err := runWorkflowReset(cmd, nil); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "customized") || !strings.Contains(out.String(), "Workflow reset") {
				t.Fatalf("reset treated an untouched default.yaml as customized: %q", out.String())
			}
			if data, err := os.ReadFile(path); err != nil || string(data) != string(defaultWorkflowFile(bundled)) {
				t.Fatalf("reset wrote %d bytes, err %v; want header plus bundled", len(data), err)
			}
		})
	}
}
