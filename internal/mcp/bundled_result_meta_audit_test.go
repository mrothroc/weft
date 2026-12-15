package mcp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"encoding/json"
	gomcp "github.com/mark3labs/mcp-go/mcp"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/plugin/bundled"
)

func auditResponseMeta(raw []byte, location string) error {
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return fmt.Errorf("malformed response %s: %w", location, err)
	}
	if obj, ok := value.(map[string]any); ok {
		if _, exists := obj["_meta"]; exists {
			return fmt.Errorf("reserved top-level _meta in plugin response: %s", location)
		}
	}
	return nil
}
func auditFixtureCount(n int) error {
	if n == 0 {
		return fmt.Errorf("response metadata audit: no response fixtures inspected")
	}
	return nil
}
func classifyResponseFixture(path string) (string, error) {
	switch path {
	case "internal/storage/sqlite/testdata/process_drain_v69.sql":
		return "migration input", nil
	case "internal/storage/sqlite/testdata/released_migrations_v69.json":
		return "migration expectations", nil
	case "pluginserver/testdata/task_queue_read.golden.json":
		return "response", nil
	case "internal/gates/plan/testdata/cross_repo_corpus/golden.json",
		"internal/gates/testdata/v1_approved.json", "internal/gates/testdata/v1_deferrals.json",
		"embeddedstorage/testdata/v1_deploy_unchanged.json":
		return "gate expectations", nil
	case "internal/gates/plan/testdata/cross_repo_corpus/01_trivial.json", "internal/gates/plan/testdata/cross_repo_corpus/02_typical.json", "internal/gates/plan/testdata/cross_repo_corpus/03_high_fan_out.json", "internal/gates/plan/testdata/cross_repo_corpus/04_missing_acceptance.json", "internal/gates/plan/testdata/cross_repo_corpus/05_circular_dep.json", "internal/gates/plan/testdata/cross_repo_corpus/06_no_wiring.json", "internal/gates/plan/testdata/cross_repo_corpus/07_complex_mixed.json":
		return "input", nil
	case "reviewer/testdata/release.json", "reviewer/testdata/run.json":
		return "reviewer wire contract", nil
	default:
		return "", fmt.Errorf("unclassified fixture: %s", path)
	}
}
func TestResponseMetaAuditControls(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"empty", auditFixtureCount(0), "no response fixtures inspected"},
		{"collision", auditResponseMeta([]byte(`{"_meta":null}`), "fixture/control"), "reserved top-level _meta"},
		{"malformed", auditResponseMeta([]byte(`{`), "fixture/control"), "malformed"},
		{"unclassified", func() error { _, e := classifyResponseFixture("testdata/new.json"); return e }(), "unclassified"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
				t.Fatalf("control failed: %v", c.err)
			}
			t.Log(c.err)
		})
	}
	if e := auditResponseMeta([]byte(`{"nested":{"_meta":true}}`), "nested"); e != nil {
		t.Fatal(e)
	}
}
func stagedAuditTransport(t *testing.T, id string) (*plugin.StdioTransport, string) {
	t.Helper()
	root := t.TempDir()
	binary, err := filepath.Abs(filepath.Join("..", "plugin", "bundled", "staged", id, "bin", id))
	if err != nil {
		t.Fatal(err)
	}
	tr := plugin.NewStdioTransportNamed(binary, id)
	tr.SetEnv("WEFT_PROJECT_ROOT", root)
	tr.SetEnv("WEFT_DB", filepath.Join(root, "store.db"))
	tr.SetEnv("WEFT_HOME", root)
	tr.SetEnv("WEFT_RUNTIME_DIR", filepath.Join(root, "runtime"))
	if err = tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	if _, err = plugin.Handshake(tr, nil); err != nil {
		t.Fatal(err)
	}
	tr.StartReadLoop()
	t.Logf("staged transport: %s project: %s", binary, root)
	return tr, root
}
func auditReplay(t *testing.T, tr plugin.Transport, tool string, args map[string]any) *plugin.Response {
	t.Helper()
	params, _ := json.Marshal(map[string]any{"tool": tool, "arguments": args})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := tr.Send(ctx, &plugin.Request{Type: plugin.TypeRequest, Component: "tools", Method: "handle", Params: params, RequestID: fmt.Sprintf("audit-%d", time.Now().UnixNano())})
	if err != nil {
		var refused *plugin.ProtocolError
		if errors.As(err, &refused) {
			return &plugin.Response{Error: refused}
		}
		t.Fatalf("replay %s: %v", tool, err)
	}
	if resp == nil {
		t.Fatalf("replay %s: empty response", tool)
	}
	return resp
}
func TestBundledToolResponseMetaAudit(t *testing.T) {
	entries, _, err := bundled.Inventory()
	if err != nil {
		t.Fatal(err)
	}
	manifests := map[string]bool{}
	for _, e := range entries {
		if strings.HasSuffix(e.Path, "/plugin.yaml") {
			manifests[e.Path] = true
		}
	}
	diskRoot := filepath.Join("..", "plugin", "bundled", "staged")
	if err = filepath.WalkDir(diskRoot, func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if !d.IsDir() && d.Name() == "plugin.yaml" {
			rel, _ := filepath.Rel(filepath.Join("..", "plugin", "bundled"), path)
			manifests[filepath.ToSlash(rel)] = true
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	plugins, tools, inputs, recorded, replays := 0, 0, 0, 0, 0
	for path := range manifests {
		raw, e := bundled.FS.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		manifest, e := plugin.ParseManifest(raw)
		if e != nil {
			t.Fatal(e)
		}
		if manifest.Bundle == nil || len(manifest.Bundle.Tools) == 0 {
			continue
		}
		plugins++
		tools += len(manifest.Bundle.Tools)
		t.Logf("plugin declaration: %s", path)
		for _, tool := range manifest.Bundle.Tools {
			if tool.SchemaPath != "" {
				schemaPath := filepath.ToSlash(filepath.Join(filepath.Dir(path), tool.SchemaPath))
				schema, e := bundled.FS.ReadFile(schemaPath)
				if e != nil {
					t.Fatal(e)
				}
				if !json.Valid(schema) {
					t.Fatalf("malformed input schema: %s", schemaPath)
				}
				inputs++
				t.Logf("input schema: %s", schemaPath)
			}
		}
		source, e := filepath.Abs(filepath.Join("..", "..", "plugins", manifest.Name))
		if e != nil {
			t.Fatal(e)
		}
		before := recorded
		for _, fixtureRoot := range []string{source, filepath.Join(diskRoot, manifest.Name)} {
			root, e := os.OpenRoot(fixtureRoot)
			if e != nil {
				t.Fatal(e)
			}
			defer func() { _ = root.Close() }()
			fixtureFS := root.FS()
			e = fs.WalkDir(fixtureFS, ".", func(rel string, d fs.DirEntry, e error) error {
				if e != nil {
					return e
				}
				if d.IsDir() || !strings.Contains("/"+rel, "/testdata/") || !strings.HasSuffix(rel, ".json") {
					return nil
				}
				file := filepath.Join(fixtureRoot, filepath.FromSlash(rel))
				class, e := classifyResponseFixture(rel)
				if e != nil {
					return e
				}
				data, e := fs.ReadFile(fixtureFS, rel)
				if e != nil {
					return e
				}
				if !json.Valid(data) {
					return fmt.Errorf("malformed fixture: %s", file)
				}
				t.Logf("fixture: %s classification: %s", file, class)
				if class != "response" {
					return nil
				}
				var roots map[string]json.RawMessage
				if e = json.Unmarshal(data, &roots); e != nil {
					return e
				}
				for label, response := range roots {
					if label == "refusals" {
						var refusals []map[string]json.RawMessage
						if e = json.Unmarshal(response, &refusals); e != nil {
							return e
						}
						for i, refusal := range refusals {
							if _, exists := refusal["code"]; !exists {
								return fmt.Errorf("unclassified refusal fixture: %s", file)
							}
							if _, exists := refusal["message"]; !exists {
								return fmt.Errorf("unclassified refusal fixture: %s", file)
							}
							delete(refusal, "params")
							body, _ := json.Marshal(refusal)
							if e = auditResponseMeta(body, fmt.Sprintf("%s#/%s/%d", file, label, i)); e != nil {
								return e
							}
							recorded++
						}
					} else {
						switch label {
						case "queued", "leased", "completed", "failed":
						default:
							return fmt.Errorf("unclassified response fixture root: %s#/%s", file, label)
						}
						if e = auditResponseMeta(response, file+"#/"+label); e != nil {
							return e
						}
						recorded++
					}
				}
				return nil
			})
			if e != nil {
				t.Fatal(e)
			}
		}
		if recorded == before {
			t.Fatalf("no recorded response fixtures for %s", manifest.Name)
		}
		if manifest.Name != "weft-local" {
			t.Fatalf("unclassified replay provider: %s", manifest.Name)
		}
		tr, root := stagedAuditTransport(t, manifest.Name)
		for _, scenario := range []struct {
			name    string
			args    map[string]any
			failure bool
		}{{"ping", map[string]any{"action": "status"}, false}, {"invalid echo", map[string]any{"action": "echo"}, true}} {
			resp := auditReplay(t, tr, "ping", scenario.args)
			if (resp.Error != nil) != scenario.failure {
				t.Fatalf("unexpected %s result: %+v", scenario.name, resp)
			}
			body := []byte(resp.Result)
			if resp.Error != nil {
				body, _ = json.Marshal(resp.Error)
			}
			if e = auditResponseMeta(body, manifest.Name+"/"+scenario.name); e != nil {
				t.Fatal(e)
			}
			replays++
			t.Logf("replay: %s/%s", manifest.Name, scenario.name)
		}
		file := filepath.Join(root, "sample.go")
		companion := filepath.Join(root, "sample_test.go")
		for _, p := range []string{file, companion} {
			if e = os.WriteFile(p, []byte("package sample\n"), 0600); e != nil {
				t.Fatal(e)
			}
		}
		for _, async := range []bool{false, true} {
			resp := auditReplay(t, tr, "code", map[string]any{"action": "review", "root": root, "code_files": file + "," + companion, "guidance": "Check correctness", "async": async})
			if resp.Error != nil {
				t.Fatal(resp.Error)
			}
			if e = auditResponseMeta(resp.Result, "weft-local/code_review"); e != nil {
				t.Fatal(e)
			}
			var obj map[string]json.RawMessage
			_ = json.Unmarshal(resp.Result, &obj)
			var paths map[string]any
			_ = json.Unmarshal(obj["path_resolution"], &paths)
			if len(paths) != 3 {
				t.Fatalf("missing path_resolution: %s", resp.Result)
			}
			replays++
			t.Logf("replay: code_review async=%v path_resolution=%s", async, obj["path_resolution"])
			obj["_meta"] = obj["path_resolution"]
			delete(obj, "path_resolution")
			old, _ := json.Marshal(obj)
			control := auditResponseMeta(old, fmt.Sprintf("weft-local/code_review async=%v old-key control", async))
			if control == nil {
				t.Fatal("old-key control did not fail")
			}
			t.Logf("EXPECTED CONTROL FAILURE: %v", control)
		}
		// Replay the shipped control-output scenario using its schema-owned selector.
		doc := filepath.Join(root, "sample.md")
		if e = os.WriteFile(doc, []byte("# sample\n"), 0600); e != nil {
			t.Fatal(e)
		}
		resp := auditReplay(t, tr, "doc-regions", map[string]any{"action": "list", "output": "json"})
		if resp.Error != nil {
			t.Fatal(resp.Error)
		}
		control, ok := coreplugin.DecodeCLIControl(resp.Result)
		if !ok {
			t.Fatalf("missing CLI control scenario: %s", resp.Result)
		}
		for stream, value := range map[string]string{"stdout": control.Stdout, "stderr": control.Stderr} {
			if json.Valid([]byte(value)) {
				if e = auditResponseMeta([]byte(value), "control/"+stream); e != nil {
					t.Fatal(e)
				}
			}
		}
		replays++
		t.Log("replay: CLI-control doc-regions")
	}
	if plugins == 0 || tools == 0 {
		t.Fatal("no tool-bearing plugins inspected")
	}
	if err = auditFixtureCount(recorded + replays); err != nil {
		t.Fatal(err)
	}
	t.Logf("plugins=%d tools=%d input schemas=%d; 0 declared response schemas (the bundle format declares inputs only); recorded responses=%d replays=%d", plugins, tools, inputs, recorded, replays)
}
func TestBundledProxyServingIdentity(t *testing.T) {
	tr, _ := stagedAuditTransport(t, "weft-local")
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			p := identityProxy(tr)
			p.name = "ping"
			p.timeout = 30 * time.Second
			req := gomcp.CallToolRequest{}
			req.Params.Arguments = map[string]any{"action": "status"}
			if failure {
				req.Params.Arguments = map[string]any{"action": "echo"}
			}
			r, e := p.Handle(context.Background(), req)
			if e != nil {
				t.Fatal(e)
			}
			if r.IsError != failure {
				t.Fatal("unexpected error flag")
			}
			assertResultIdentity(t, r, "missing serving plugin identity in result _meta")
		})
	}
}

func TestProcessDrainMigrationFixtureClassification(t *testing.T) {
	for path, want := range map[string]string{
		"internal/storage/sqlite/testdata/released_migrations_v69.json": "migration expectations",
		"internal/storage/sqlite/testdata/process_drain_v69.sql":        "migration input",
	} {
		got, err := classifyResponseFixture(path)
		if err != nil || got != want {
			t.Fatalf("fixture %s: class=%q err=%v", path, got, err)
		}
	}
}
