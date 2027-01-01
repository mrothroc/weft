package runtime

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/shlex"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestFirstUseDocsCLI(t *testing.T) {
	dir := t.TempDir()
	run := firstUseCLI(t, dir)
	runFirstUseJourney(t, dir, run)
}

// Exercise the published YAML against the same plugin that serves the guide.
func TestFirstWorkflowDocsCLI(t *testing.T) {
	dir := t.TempDir()
	run := firstUseCLI(t, dir)
	guide := run("docs", "get", "--topic", "first-workflow")
	process, _, _ := strings.Cut(guide, "Create `.weft/daemon.yaml`")
	definition := firstUseDocFence(t, process, "yaml")
	if err := os.WriteFile(filepath.Join(dir, ".weft", "process.yaml"), []byte(definition), 0o600); err != nil {
		t.Fatal(err)
	}
	shown := run("workflow", "show")
	if !strings.Contains(shown, "first-workflow") || !strings.Contains(shown, "gate: verification") {
		t.Fatalf("expected first-workflow with a verification binding, got %s", shown)
	}
}

// firstUseVerificationHeading is the stable pointer to the minimal
// verification.commands example in the first-use-recipes topic.
const firstUseVerificationHeading = "### Declare a repository verification command"

// firstUseJourneyHeading and firstUseCompletionHeading are the stable pointers
// into the served first-use topic. The CLI journey and its acceptance block
// live inside section 1 now that MCP registration and dispatch follow the
// verified task, so select them by heading instead of by section number.
// Other surfaces point users at these headings; keep them stable.
const (
	firstUseJourneyHeading    = "### Give the work a home"
	firstUseCompletionHeading = "### Do, verify, and complete the work"
)

func TestFirstUseDocsVerification(t *testing.T) {
	dir := t.TempDir()
	run := firstUseCLI(t, dir)
	recipe := run("docs", "get", "--topic", "first-use-recipes")
	// Other surfaces point users at this heading; keep it stable.
	_, section, found := strings.Cut(recipe, "\n"+firstUseVerificationHeading+"\n")
	if !found {
		t.Fatalf("served first-use-recipes topic has no %q section", firstUseVerificationHeading)
	}
	section, _, _ = strings.Cut(section, "\n#")
	plan := firstUseDocFence(t, section, "yaml")
	if err := os.WriteFile(filepath.Join(dir, ".weft", "verification.yaml"), []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}

	// The declaration must reject the missing purpose file and pass once
	// the documented journey writes it.
	firstUseVerification(t, dir, false)
	runFirstUseJourney(t, dir, run)
	firstUseVerification(t, dir, true)
}

func firstUseCLI(t *testing.T, dir string) func(...string) string {
	t.Helper()
	home := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, "", dir, []string{"HOME=" + home}, args...)
		e2eutil.RequireCommandSuccess(t, args, stdout, stderr, err)
		return stdout
	}
	run("init")
	return run
}

func runFirstUseJourney(t *testing.T, dir string, run func(...string) string) {
	t.Helper()
	doc := run("docs", "get", "--topic", "first-use")
	steps := firstUseSection(t, doc, firstUseJourneyHeading)
	var commands [][]string
	var actions []string
	fenced := false
	for _, line := range strings.Split(steps, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced || !strings.HasPrefix(line, "weft ") {
			continue
		}
		args, err := shlex.Split(line)
		if err != nil || len(args) < 3 {
			t.Fatalf("parse documented command %q: %v", line, err)
		}
		// The guide marks all workspace commands as optional.
		if args[1] == "workspace" {
			continue
		}
		commands = append(commands, args[1:])
		actions = append(actions, strings.Join(args[1:3], " "))
	}

	want := []string{"projects list", "projects create", "tasks create", "tasks claim", "tasks update",
		"tasks log_progress", "tasks complete", "tasks get", "tasks list_status_history"}
	if !slices.Equal(actions, want) {
		// Run the extracted commands as well so a refused step is visible.
		t.Errorf("documented commands = %q, want %q", actions, want)
	}

	completion := firstUseSection(t, steps, firstUseCompletionHeading)
	acceptance := firstUseDocFence(t, completion, "bash")
	var projectID, taskID string
	for i, args := range commands {
		action := actions[i]
		if action == "tasks complete" {
			if err := os.WriteFile(filepath.Join(dir, "PURPOSE.md"), []byte("First useful result\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-ec", acceptance)
			cmd.Dir = dir
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("documented acceptance command: %v\n%s", err, output)
			}
		}

		replacements := strings.NewReplacer("<project-id>", projectID, "<task-id>", taskID)
		for j, arg := range args {
			args[j] = replacements.Replace(arg)
		}
		out := run(args...)
		switch action {
		case "projects create":
			projectID = e2eutil.ExtractID(t, out)
		case "tasks create":
			taskID = e2eutil.ExtractID(t, out)
		case "tasks complete":
			// The first-use path skips optional workspace binding. Its suggested
			// next command must still work for this project without extra setup.
			var response struct {
				Guidance struct {
					Actions []struct {
						Command string `json:"command"`
					} `json:"required_actions"`
				} `json:"pattern_guidance"`
			}
			if err := json.Unmarshal([]byte(out), &response); err != nil || len(response.Guidance.Actions) == 0 {
				t.Fatalf("missing completion guidance: %v\n%s", err, out)
			}
			next, err := shlex.Split(response.Guidance.Actions[0].Command)
			if err != nil || len(next) < 3 || !slices.Equal(next[:3], []string{"weft", "tasks", "list"}) {
				t.Fatalf("expected task list after completion, got %q: %v", next, err)
			}
			run(next[1:]...)
		case "tasks get":
			var task struct {
				ID     string `json:"id"`
				Status string `json:"status"`
			}
			if err := json.Unmarshal([]byte(out), &task); err != nil || task.ID != taskID || task.Status != "completed" {
				t.Fatalf("documented tasks get did not show the completed task: %v\n%s", err, out)
			}
			t.Log("documented tasks get returned completed")
		}
	}
}

// firstUseSection returns a level-3 heading plus the text up to the next
// level-2 heading. It fails loudly when the heading is missing rather than
// silently selecting the wrong section by number.
func firstUseSection(t *testing.T, doc, heading string) string {
	t.Helper()
	_, section, found := strings.Cut(doc, "\n"+heading+"\n")
	if !found {
		t.Fatalf("served first-use topic has no %q heading", heading)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	return heading + "\n" + section
}

func firstUseDocFence(t *testing.T, doc, language string) string {
	t.Helper()
	pattern := regexp.MustCompile("(?ms)^```" + language + "\n(.+?)^```$")
	blocks := pattern.FindAllStringSubmatch(doc, -1)
	if len(blocks) != 1 {
		t.Fatalf("found %d %s examples in the served doc section, want one", len(blocks), language)
	}
	return blocks[0][1]
}

func firstUseVerification(t *testing.T, dir string, passed bool) {
	t.Helper()
	stdout, stderr, err := e2eutil.RunCLIInDirWithEnv(t, "", dir, []string{"HOME=" + t.TempDir()},
		"gate", "run", "verification", "--evidence", "{}")
	wantCode, wantText := "GATE_PASSED", "Declared verification commands passed"
	if passed {
		e2eutil.RequireCommandSuccess(t, []string{"gate", "run", "verification"}, stdout, stderr, err)
	} else {
		wantCode, wantText = "GATE_FAILED", "test -s PURPOSE.md"
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 {
			t.Fatalf("verification without PURPOSE.md: want exit 2, got %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
		}
	}
	var verdict struct {
		Code     string `json:"code"`
		Provider string `json:"provider"`
		Passed   *bool  `json:"passed"`
	}
	if err := json.Unmarshal([]byte(stdout), &verdict); err != nil || verdict.Code != wantCode ||
		verdict.Provider != "weft-local" || verdict.Passed == nil || *verdict.Passed != passed ||
		!strings.Contains(stdout, wantText) {
		t.Fatalf("verification: want %s naming %q, decode error %v\nstdout: %s\nstderr: %s", wantCode, wantText, err, stdout, stderr)
	}
	t.Logf("verification returned %s: %s", verdict.Code, wantText)
}
