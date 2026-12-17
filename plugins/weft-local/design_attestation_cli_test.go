package weftlocal_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

type attestationCLITransport struct {
	local     *weftlocal.Plugin
	calls     int
	arguments map[string]any
}

func (s *attestationCLITransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	s.calls++
	var input struct {
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &input); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(input.Arguments, &s.arguments); err != nil {
		return nil, err
	}
	result, err := s.local.HandleRequest(ctx, input.Tool, input.Arguments)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: result}, nil
}
func (*attestationCLITransport) Listen(context.Context) <-chan plugin.Message { return nil }
func (*attestationCLITransport) Close() error                                 { return nil }

func attestationCLICommand(t *testing.T, transport *attestationCLITransport) (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	raw, err := os.ReadFile("schemas/designs.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	root.SetOut(stdout)
	root.SetErr(stderr)
	if err := pluginproxy.Register(root, []app.ActiveBundleTool{{Name: "designs", Schema: mcp.FlattenPluginSchema(schema), ActionSchemas: mcp.ActionSchemasByName(schema), Component: "tools", Timeout: 5 * time.Second, OwnerPlugin: "weft-local", Transport: transport}}); err != nil {
		t.Fatal(err)
	}
	return root, stdout, stderr
}
func attestationCLISetup(t *testing.T) (*attestationCLITransport, []string, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	p, err := weftlocal.New(filepath.Join(root, "sdlc.db"), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	call := func(tool string, arguments map[string]any) map[string]any {
		t.Helper()
		raw, err := json.Marshal(arguments)
		if err != nil {
			t.Fatal(err)
		}
		out, err := p.HandleRequest(context.Background(), tool, raw)
		if err != nil {
			t.Fatal(err)
		}
		var response map[string]any
		if err := json.Unmarshal(out, &response); err != nil {
			t.Fatal(err)
		}
		return response
	}
	project := call("projects", map[string]any{"action": "create", "name": "CLI attestation"})
	task := call("tasks", map[string]any{"action": "create", "project_id": project["id"], "name": "CLI reviewed design", "needs_design": true})
	content := `{"problem_analysis":"Review the implementation approach.","proposed_solution":{"summary":"Implement the chosen approach.","alternatives_considered":["Leave unchanged","Use another approach"]},"implementation_plan":{"phases":["Implement","Verify"]},"technical_decisions":"Use existing transaction boundaries.","testing_strategy":"Test atomicity and independence.","risk_assessment":"Check stale evidence and rollback."}`
	call("designs", testfixture.DesignInput(map[string]any{"action": "store", "task_id": task["id"], "agent_id": "author"}, content))
	review := call("designs", map[string]any{"action": "review", "task_id": task["id"]})
	if review["status"] != "structural_precondition_passed" {
		t.Fatalf("invalid structural fixture: %+v", review)
	}
	return &attestationCLITransport{local: p}, []string{"designs", "attest", "--task-id", task["id"].(string), "--structural-review-id", review["structural_review_id"].(string), "--reviewer-id", "reviewer", "--reviewer-kind", "human", "--verdict", "APPROVED"}, root
}

func TestDesignAttestationCLI_GeneratedFlagsAndHelp(t *testing.T) {
	transport := &attestationCLITransport{}
	root, out, _ := attestationCLICommand(t, transport)
	command, _, err := root.Find([]string{"designs", "attest"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"task-id", "structural-review-id", "reviewer-id", "reviewer-kind", "verdict", "findings-file"} {
		flag := command.Flags().Lookup(name)
		if flag == nil || flag.Value.Type() != "string" {
			t.Fatalf("schema-derived flag missing: %s", name)
		}
	}
	for _, name := range []string{"force", "approver", "agent-id", "async"} {
		if command.Flags().Lookup(name) != nil {
			t.Fatalf("inapplicable attest flag advertised: %s", name)
		}
	}
	root.SetArgs([]string{"designs", "attest", "--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("help rc should be zero: %v", err)
	}
	for _, text := range []string{"--structural-review-id", "--reviewer-kind", "agent or human", "independent", "--findings-file", "256 KiB", "NEEDS_REVISION", "immutable", "null or empty"} {
		if !strings.Contains(out.String(), text) {
			t.Fatalf("help missing %q: %s", text, out)
		}
	}
	if transport.calls != 0 {
		t.Fatal("help dispatched to plugin")
	}
}
func TestDesignAttestationCLI_RealPluginContracts(t *testing.T) {
	for _, arm := range []string{"approved_optional", "approved_null", "approved_empty", "negative_null", "negative_empty", "negative_null_file", "negative_empty_file", "negative_missing", "negative_file", "negative_json", "both", "self", "stale", "missing_flag"} {
		t.Run(arm, func(t *testing.T) {
			transport, args, projectRoot := attestationCLISetup(t)
			code := ""
			rule := ""
			switch arm {
			case "approved_null", "approved_empty", "negative_null", "negative_empty", "negative_null_file", "negative_empty_file":
				value := "null"
				if strings.Contains(arm, "empty") {
					value = "[]"
				}
				if strings.HasPrefix(arm, "negative_") {
					args[len(args)-1] = "NEEDS_REVISION"
					code = "INVALID_PARAMS"
					rule = "findings_required"
				}
				args = append(args, "--json", `{"findings":`+value+`}`)
				if strings.HasSuffix(arm, "_file") {
					if err := os.WriteFile(filepath.Join(projectRoot, "findings.json"), []byte(`[{"message":"revise","severity":"MEDIUM"}]`), 0600); err != nil {
						t.Fatal(err)
					}
					args = append(args, "--findings-file", "findings.json")
					code, rule = "", ""
				}
			case "negative_missing":
				args[len(args)-1] = "NEEDS_REVISION"
				code = "INVALID_PARAMS"
				rule = "findings_required"
			case "negative_file":
				args[len(args)-1] = "NEEDS_REVISION"
				name := filepath.Join(projectRoot, "findings.json")
				if err := os.WriteFile(name, []byte(`[{"message":"revise","severity":"MEDIUM"}]`), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--findings-file", "findings.json")
			case "negative_json":
				args[len(args)-1] = "NEEDS_REVISION"
				args = append(args, "--json", `{"findings":[{"message":"revise","severity":"MEDIUM"}]}`)
			case "both":
				args = append(args, "--findings-file", "findings.json", "--json", `{"findings":[{"message":"revise","severity":"MEDIUM"}]}`)
				code = "INVALID_PARAMS"
				rule = "findings_mutually_exclusive"
			case "self":
				args[7] = "author"
				code = "FORBIDDEN"
				rule = "reviewer_not_design_author"
			case "stale":
				args[5] = "missing-receipt"
				code = "NOT_FOUND"
			case "missing_flag":
				args = args[:len(args)-2]
				code = "required"
			}
			root, out, stderr := attestationCLICommand(t, transport)
			root.SetArgs(args)
			err := root.Execute()
			if code != "" {
				if err == nil || !strings.Contains(err.Error()+stderr.String(), code) {
					t.Fatalf("CLI refusal lost code %s: %v / %s", code, err, stderr)
				}
				if rule != "" && !strings.Contains(err.Error()+stderr.String(), rule) {
					t.Fatalf("CLI refusal lost rule %s: %v / %s", rule, err, stderr)
				}
				if code != "required" {
					var exit interface{ ExitCode() int }
					if !errors.As(err, &exit) || exit.ExitCode() != 1 {
						t.Fatalf("refusal must exit one: %v", err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("CLI success must exit zero: %v / %s", err, stderr)
			}
			if transport.arguments["action"] != "attest" || transport.arguments["reviewer_kind"] != "human" || transport.arguments["structural_review_id"] != args[5] {
				t.Fatalf("flat schema arguments lost: %+v", transport.arguments)
			}
			var got struct {
				Task struct {
					Status string `json:"status"`
				} `json:"task"`
				Attestation struct {
					Findings []any `json:"findings"`
				} `json:"attestation"`
			}
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			target := "ready_for_implementation"
			if strings.HasPrefix(arm, "negative_") {
				target = "needs_design"
			}
			if got.Task.Status != target || got.Attestation.Findings == nil {
				t.Fatalf("CLI result lost adjudication: %s", out)
			}
		})
	}
}
