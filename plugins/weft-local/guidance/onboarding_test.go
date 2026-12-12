package guidance_test

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp/docs"
	guide "wefthq.dev/weft/plugins/weft-local/guidance"
)

func TestOnboardingLifecycleOrder(t *testing.T) {
	// go test runs in the package directory, including with -trimpath.
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	readme, reference, _ := strings.Cut(read("../../../README.md"), "# Tasks\n")
	firstUse, err := docs.Render("first-use", read("../docs/first-use.md"), docs.CLI)
	if err != nil {
		t.Fatal(err)
	}

	// Claim is already done and completion depends on ownership, so those
	// two steps appear in the response prose, not as required actions.
	g := guide.ClaimGuidance("task-1", "Task", "agent-1")
	var steps []string
	if strings.HasPrefix(g.Guidance, "Task 'Task' claimed.") {
		steps = append(steps, "tasks action=claim")
	}
	for _, action := range g.RequiredActions {
		steps = append(steps, action.Command)
	}
	if strings.Contains(g.Guidance, "For solo work, you complete the task yourself") {
		steps = append(steps, "tasks action=complete")
	}

	command := regexp.MustCompile(`(?m)^[ \t]*(?:weft tasks |tasks action=)(claim|update|log_progress|complete)\b.*$`)
	inProgress := regexp.MustCompile(`(?:--status |status=)in_progress( |$)`)
	zero := regexp.MustCompile(`(?:--percentage |percentage=)0( |$)`)
	notes := regexp.MustCompile(`(?:--notes |notes=)["']?[^"'\s]`)
	want := []string{"claim", "in_progress", "log_progress 0 with notes", "complete"}
	for name, body := range map[string]string{
		"README":           readme,
		"README reference": reference,
		"first-use":        firstUse,
		"ClaimGuidance":    strings.Join(steps, "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			var got []string
			body = strings.ReplaceAll(body, "\\\n", " ")
			for _, match := range command.FindAllStringSubmatch(body, -1) {
				line, step := match[0], match[1]
				switch step {
				case "update":
					if inProgress.MatchString(line) {
						step = "in_progress"
					}
				case "log_progress":
					if slices.Contains(got, "log_progress 0 with notes") {
						continue // Later progress varies with the work.
					}
					if zero.MatchString(line) && notes.MatchString(line) {
						step = "log_progress 0 with notes"
					}
				}
				got = append(got, step)
			}
			if !slices.Equal(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}
