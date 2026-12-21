//go:build unix

package enrolltest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
)

// The overlay records at real entries before any effect, and never ships hooks.
func TestAdhocEnrollHostOnlyProcess(t *testing.T) {
	cliartifact.ParallelProcess(t)
	f := newEnrollmentFixtureExplicit(t)
	repo, e := cliartifact.AbsRepositoryPath(".")
	if e != nil {
		t.Fatal(e)
	}
	targets := [][2]string{
		{"internal/cli/root.go", "initializeApp"},
		{"internal/cli/pluginproxy_bootstrap.go", "bootstrapEmbeddedProxyTools"},
		{"internal/app/app.go", "NewWithContext"},
		{"internal/plugin/discovery_policy.go", "DiscoverEnabled"},
		{"internal/plugin/manager_load.go", "LoadSubset"},
		{"internal/authconfig/snapshot.go", "BuildPluginConfigSnapshot"},
		{"internal/plugin/transport_stdio.go", "NewStdioTransportWithMode"},
		{"internal/plugin/transport_stdio.go", "Start"},
		{"internal/executor/registry_resolution.go", "resolveExecutionLocked"},
		{"core/execproc/execproc.go", "Run"},
		{"internal/daemon/dispatch/dispatch.go", "Submit"},
		{"internal/plugin/bundled_materializer.go", "MaterializeBundled"},
		{"internal/app/app_plugins.go", "extractActiveMetaWorkflows"},
	}
	dir := t.TempDir()
	replace := enrollmentOverlayBase(t)
	grouped := map[string][]string{}
	for _, target := range targets {
		grouped[target[0]] = append(grouped[target[0]], target[1])
	}
	fileIndex := 0
	for path, names := range grouped {
		source := filepath.Join(repo, path)
		readPath := source
		if prior := replace[source]; prior != "" {
			readPath = prior
		}
		raw, e := os.ReadFile(readPath)
		if e != nil {
			t.Fatal(e)
		}
		fs := token.NewFileSet()
		file, e := parser.ParseFile(fs, source, raw, 0)
		if e != nil {
			t.Fatal(e)
		}
		type edit struct {
			at     int
			insert string
		}
		edits := []edit{{fs.Position(file.Name.End()).Offset, "\nimport enrollRecorderOS \"os\"\n"}}
		var controls strings.Builder
		for _, name := range names {
			var fn *ast.FuncDecl
			for _, decl := range file.Decls {
				candidate, ok := decl.(*ast.FuncDecl)
				if ok && candidate.Name.Name == name {
					if fn != nil {
						t.Fatalf("ambiguous recorder entry %s", name)
					}
					fn = candidate
				}
			}
			if fn == nil {
				t.Fatalf("missing recorder entry %s", name)
			}
			tag := path + ":" + name
			body := fmt.Sprintf(`
 if p := enrollRecorderOS.Getenv("GO_WEFT_ENROLL_RECORDER"); p != "" { f,e := enrollRecorderOS.OpenFile(p,enrollRecorderOS.O_WRONLY|enrollRecorderOS.O_APPEND|enrollRecorderOS.O_CREATE,0600); if e!=nil { panic(e) }; _,e=f.WriteString(%q+"\n"); if e!=nil {panic(e)}; if e=f.Close();e!=nil{panic(e)}; panic("forbidden enrollment entry") }
`, tag)
			edits = append(edits, edit{fs.Position(fn.Body.Lbrace).Offset + 1, body})
			fmt.Fprintf(&controls, "\nfunc init(){ if enrollRecorderOS.Getenv(\"GO_WEFT_ENROLL_CONTROL\")==%s {", strconv.Quote(tag))
			call := name
			if fn.Recv != nil {
				var typ bytes.Buffer
				_ = format.Node(&typ, fs, fn.Recv.List[0].Type)
				fmt.Fprintf(&controls, "var receiver %s;", typ.String())
				call = "receiver." + name
			}
			var args []string
			index := 0
			for _, field := range fn.Type.Params.List {
				count := len(field.Names)
				if count == 0 {
					count = 1
				}
				typ := field.Type
				ellipsis, variadic := typ.(*ast.Ellipsis)
				if variadic {
					typ = &ast.ArrayType{Elt: ellipsis.Elt}
				}
				var rendered bytes.Buffer
				_ = format.Node(&rendered, fs, typ)
				for j := 0; j < count; j++ {
					arg := fmt.Sprintf("a%d", index)
					index++
					fmt.Fprintf(&controls, "var %s %s;", arg, rendered.String())
					if variadic {
						arg += "..."
					}
					args = append(args, arg)
				}
			}
			fmt.Fprintf(&controls, "%s(%s) } }\n", call, strings.Join(args, ","))
		}
		// Offset edits are applied in descending order.
		for i := 0; i < len(edits); i++ {
			for j := i + 1; j < len(edits); j++ {
				if edits[j].at > edits[i].at {
					edits[i], edits[j] = edits[j], edits[i]
				}
			}
		}
		for _, change := range edits {
			raw = append(append(append([]byte{}, raw[:change.at]...), []byte(change.insert)...), raw[change.at:]...)
		}
		raw = append(raw, controls.String()...)
		dst := filepath.Join(dir, fmt.Sprintf("overlay-%d.go", fileIndex))
		if e = enrollmenttest.WriteFixtureFile(dst, raw, 0600); e != nil {
			t.Fatal(e)
		}
		replace[source] = dst
		fileIndex++
	}
	overlay := filepath.Join(dir, "overlay.json")
	raw, e := json.Marshal(struct{ Replace map[string]string }{replace})
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(overlay, raw, 0600); e != nil {
		t.Fatal(e)
	}
	binary := filepath.Join(dir, "enroll.test")
	build := cliartifact.OwnedGoCommand(t, t.Context(), "test", "-c", "-overlay", overlay, "-o", binary, "./internal/cli")
	build.Dir = repo
	build.Env = os.Environ()
	if out, e := cliartifact.RunCLICompileContext(t.Context(), build, cliartifact.EnrollmentOverlay); e != nil {
		t.Fatalf("build entry-recorder overlay: %v\n%s", e, out)
	}
	f.setenv("GO_WEFT_ENROLL_TEST_BINARY", binary)
	trace := filepath.Join(dir, "entries")
	f.setenv("GO_WEFT_ENROLL_RECORDER", trace)
	for _, target := range targets {
		tag := target[0] + ":" + target[1]
		t.Run("control/"+target[1], func(t *testing.T) {
			_ = os.Remove(trace)
			cmd := enrollmentChildExplicit(t, f.inputs, "enroll-cli", "adhoc", "--help")
			cmd.Env = append(cmd.Env, "GO_WEFT_ENROLL_CONTROL="+tag)
			if out, e := cmd.CombinedOutput(); e == nil {
				t.Fatalf("entry control did not refuse: %s", out)
			}
			raw, e := os.ReadFile(trace)
			if e != nil || string(raw) != tag+"\n" {
				t.Fatalf("entry control did not record %s: %s %v", tag, raw, e)
			}
		})
	}
	_ = os.Remove(trace)
	for _, args := range [][]string{nil, nil, {"--rotate"}} {
		out, diag, e := f.invoke(t, args...)
		if raw, readErr := os.ReadFile(trace); !os.IsNotExist(readErr) {
			t.Fatalf("enroll reached forbidden entries: %s (%v)", raw, readErr)
		}
		if e != nil {
			t.Fatalf("recorded host-only enroll failed: %v %s %s", e, out, diag)
		}
	}
	for _, args := range [][]string{{"adhoc", "enroll", "--help"}, {"adhoc", "enroll", "--unknown"}, {"__complete", "adhoc", "enroll", "--"}} {
		cmd := enrollmentChildExplicit(t, f.inputs, "enroll-cli", args...)
		_, _ = cmd.CombinedOutput()
	}
	if raw, e := os.ReadFile(trace); !os.IsNotExist(e) {
		t.Fatalf("enroll reached forbidden entries: %s (%v)", raw, e)
	}
}
