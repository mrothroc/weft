package guidance_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	guide "wefthq.dev/weft/plugins/weft-local/guidance"
	"wefthq.dev/weft/plugins/weft-local/schemas"
)

// Match whole parameter values before scanning for the next command in prose.
// Placeholders may contain spaces or pipes, and quoted values may contain
// punctuation or text that looks like another parameter.
const templateValue = `(?:"(?:[^"\\]|\\.)*"|<[^>]+>|[^\s"'()<>,.;\x60]+)`

var (
	mcpTemplate = regexp.MustCompile(`\b(\w+) action=(\w+)((?: \w+=` + templateValue + `)*)`)
	mcpParam    = regexp.MustCompile(` (\w+)=(` + templateValue + `)`)
	cliTemplate = regexp.MustCompile(`\bweft (\w+) (\w+)((?: --[\w-]+ ` + templateValue + `)*)`)
	cliParam    = regexp.MustCompile(` --([\w-]+) (` + templateValue + `)`)
)

func TestGuidanceCommandsIncludeRequiredParameters(t *testing.T) {
	const taskID, releaseID, agentID = "task-1", "release-1", "agent-1"
	release := guide.ReleaseRef{ID: releaseID, Name: "Release"}
	lanes := mcp.WorkerLaneSnapshot{RemoteOnline: 1}
	active, _ := guide.ReleaseNotInProgressHint(&release, true)
	unreviewed, _ := guide.UnreviewedDeployedReleaseHint([]guide.ReleaseRef{release})

	cases := []struct {
		name      string
		responses []mcp.PatternGuidance
	}{
		{"ClaimGuidance", []mcp.PatternGuidance{guide.ClaimGuidance(taskID, "Task", agentID)}},
		{"CompletionGuidance", []mcp.PatternGuidance{guide.CompletionGuidance("project-1", "Task", "Done", agentID)}},
		{"DesignCreateGuidance", []mcp.PatternGuidance{guide.DesignCreateGuidance(taskID)}},
		{"DesignReviewGuidance", []mcp.PatternGuidance{guide.DesignReviewGuidance(taskID, "review-1")}},
		{"EmptyCatalogGuidance", []mcp.PatternGuidance{guide.EmptyCatalogGuidance()}},
		{"EpicCreateGuidance", []mcp.PatternGuidance{guide.EpicCreateGuidance("epic-1", "Epic")}},
		{"JourneyCreateGuidance", []mcp.PatternGuidance{guide.JourneyCreateGuidance("journey-1", "Journey")}},
		{"ProgressGuidance", []mcp.PatternGuidance{
			guide.ProgressGuidance(taskID, "Task", 50, agentID),
			guide.ProgressGuidance(taskID, "Task", 100, agentID),
		}},
		{"ProjectCreateGuidance", []mcp.PatternGuidance{guide.ProjectCreateGuidance("project-1", "Project")}},
		{"ReleaseCreateGuidance", []mcp.PatternGuidance{
			guide.ReleaseCreateGuidance(releaseID, "Release", "planned", nil),
			guide.ReleaseCreateGuidance(releaseID, "Release", "in_progress", []string{"train:example"}, lanes),
		}},
		{"ReleaseNotInProgressHint", []mcp.PatternGuidance{active}},
		{"ReleaseReadyForReviewGuidance", []mcp.PatternGuidance{guide.ReleaseReadyForReviewGuidance(releaseID, "Release")}},
		{"ReleaseStatusGuidance", []mcp.PatternGuidance{
			guide.ReleaseStatusGuidance(releaseID, "Release", "planned"),
			guide.ReleaseStatusGuidance(releaseID, "Release", "in_progress"),
			guide.ReleaseStatusGuidance(releaseID, "Release", "in_progress", lanes),
			guide.ReleaseStatusGuidance(releaseID, "Release", "deployed"),
			guide.ReleaseStatusGuidance(releaseID, "Release", "cancelled"),
		}},
		{"ReleaseTaskGuidance", []mcp.PatternGuidance{guide.ReleaseTaskGuidance(taskID, "Task", "Reason")}},
		{"RevisionGuidance", []mcp.PatternGuidance{guide.RevisionGuidance(taskID, "Task")}},
		{"TaskCreateGuidance", []mcp.PatternGuidance{
			guide.TaskCreateGuidance(taskID, "Task", false),
			guide.TaskCreateGuidance(taskID, "Task", true),
		}},
		{"UnreviewedDeployedReleaseHint", []mcp.PatternGuidance{unreviewed}},
		{"WorkerAvailableHint", []mcp.PatternGuidance{
			guide.WorkerAvailableHint(releaseID, "Release", mcp.WorkerLaneSnapshot{}),
			guide.WorkerAvailableHint(releaseID, "Release", lanes),
		}},
	}

	covered := make(map[string]bool)
	for _, tc := range cases {
		covered[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			for _, response := range tc.responses {
				checkCommandText(t, response.Guidance, false)
				for _, step := range response.RequiredActions {
					if step.Command != "" {
						checkCommandText(t, step.Command, true)
					}
					checkCommandText(t, step.Description, false)
				}
			}
		})
	}

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		// Every exported package function constructs guidance.
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && fn.Recv == nil && fn.Name.IsExported() && !covered[fn.Name.Name] {
				t.Errorf("exported constructor %s is missing from the guidance test table", fn.Name.Name)
			}
		}
	}
}

func checkCommandText(t *testing.T, text string, wholeCommand bool) {
	t.Helper()
	checkedWhole := false
	for _, syntax := range []struct{ command, param *regexp.Regexp }{
		{mcpTemplate, mcpParam},
		{cliTemplate, cliParam},
	} {
		for _, match := range syntax.command.FindAllStringSubmatch(text, -1) {
			checkedWhole = checkedWhole || match[0] == text
			tool, action := match[1], match[2]
			params := map[string]bool{"action": true}
			for _, param := range syntax.param.FindAllStringSubmatch(match[3], -1) {
				key := strings.ReplaceAll(param[1], "-", "_")
				params[key] = strings.TrimSpace(strings.Trim(param[2], `"`)) != ""
			}
			schema := readCommandSchema(t, tool)
			if actions := schema.Properties["action"].Enum; len(actions) > 0 && !slices.Contains(actions, action) {
				t.Errorf("%q names unadvertised action %q", match[0], action)
			}
			if missing := schema.missingParams(action, params); len(missing) > 0 {
				t.Errorf("%q missing required parameters: %s", match[0], strings.Join(missing, ", "))
			}
		}
	}
	if wholeCommand && !checkedWhole {
		t.Errorf("unrecognized action step command %q", text)
	}
}

type commandSchema struct {
	Required   []string                  `json:"required"`
	Properties map[string]schemaProperty `json:"properties"`
	OneOf      []commandSchema           `json:"oneOf"`
	AnyOf      []commandSchema           `json:"anyOf"`
}

type schemaProperty struct {
	Const string   `json:"const"`
	Enum  []string `json:"enum"`
}

func readCommandSchema(t *testing.T, tool string) commandSchema {
	t.Helper()
	var raw []byte
	var err error
	switch tool {
	case "docs":
		raw, err = json.Marshal((&mcp.DocsTool{}).Definition().InputSchema)
	case "daemon":
		raw, err = json.Marshal((&mcp.DaemonTool{}).Definition().InputSchema)
	case "worker":
		raw, err = json.Marshal(mcp.NewWorkerTool().Definition().InputSchema)
	default:
		raw, err = schemas.Read(tool)
	}
	if err != nil {
		t.Fatalf("load advertised schema for %s: %v", tool, err)
	}
	var schema commandSchema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decode advertised schema for %s: %v", tool, err)
	}
	return schema
}

func (s commandSchema) missingParams(action string, params map[string]bool) []string {
	var missing []string
	for _, field := range s.Required {
		if !params[field] {
			missing = append(missing, field)
		}
	}
	for _, alternatives := range [][]commandSchema{s.OneOf, s.AnyOf} {
		if len(alternatives) > 0 {
			missing = append(missing, missingAlternative(action, params, alternatives)...)
		}
	}
	return missing
}

func missingAlternative(action string, params map[string]bool, alternatives []commandSchema) []string {
	var arms []string
	for _, branch := range alternatives {
		if candidate := branch.Properties["action"].Const; candidate != "" && candidate != action {
			continue
		}
		missing := branch.missingParams(action, params)
		if len(missing) == 0 {
			return nil
		}
		arms = append(arms, strings.Join(missing, ", "))
	}
	if len(arms) == 0 {
		return []string{"no schema branch for action " + action}
	}
	return []string{strings.Join(arms, " or ")}
}
