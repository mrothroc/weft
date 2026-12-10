package cliartifact

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// An already-resolved fixture scope lets mapping and refusal controls validate
// actual file digests without any Go executable, child process or resolver seam.
// Real binding acquisition is covered separately by coordinator-owned runs.
func r27ResolvedScope(t *testing.T) BuildContext {
	t.Helper()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, name := range []string{"real-go", "shim-go"} {
		if err := root.WriteFile(name, []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	realPath, shimPath := filepath.Join(dir, "real-go"), filepath.Join(dir, "shim-go")
	c := BuildContext{Go: realPath, GoSHA: bytesDigest([]byte("real-go")), GoShim: shimPath, Inputs: map[string]string{shimPath: bytesDigest([]byte("shim-go"))}}
	saved := commandScope
	scope := &goCommandScope{real: goExecutable{path: c.Go, digest: c.GoSHA}, program: goExecutable{path: c.GoShim, digest: c.Inputs[c.GoShim]}}
	scope.once.Do(func() {}) // model a completed resolution; production still validates both files
	commandScope = scope
	t.Cleanup(func() { commandScope = saved })
	return c
}
func testR27Environment(t *testing.T) {
	t.Run("receipt_diagnostics", testR27ReceiptDiagnostics)
	c := r27ResolvedScope(t)
	base := []string{"PATH=/poison:/captured", "HOME=/owned-home", recipeEnv + "=/fixed/recipe.json", "R27_PRIVATE_VALUE=not-for-logs"}
	verified := replaceEnv(replaceEnv(base, realGoEnv, c.Go), shimEnv, c.GoShim)
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{"matching", verified}, {"absent", base},
		{"conflicting", replaceEnv(replaceEnv(base, realGoEnv, "/untrusted/go"), shimEnv, "/untrusted/shim")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caller := append([]string(nil), tc.env...)
			original := append([]string(nil), caller...)
			process := os.Environ()
			out, err := driverCommandEnvironment(t.Context(), c, caller)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(compilerEnvironmentKey(out), compilerEnvironmentKey(verified)) {
				t.Fatal("verified identity mapping not produced")
			}
			if environmentDigest(out) != environmentDigest(verified) {
				t.Fatal("verified environment digest differs")
			}
			if tc.name == "matching" && environmentDigest(out) != environmentDigest(original) {
				t.Fatal("normal inherited-hint digest changed at fixed recipe path")
			}
			if !reflect.DeepEqual(caller, original) || !reflect.DeepEqual(os.Environ(), process) {
				t.Fatal("caller/process environment mutated")
			}
			if len(out) > 0 {
				out[0] = "OUT_COPY_CHANGED=1"
			}
			if !reflect.DeepEqual(caller, original) {
				t.Fatal("returned slice aliases caller")
			}
		})
	}
	for _, tc := range []struct {
		name, want string
		mutate     func(*BuildContext)
	}{
		{"real_path", "compiler differs from captured build context", func(c *BuildContext) { c.Go += "-other" }},
		{"real_digest", "compiler differs from captured build context", func(c *BuildContext) { c.GoSHA = "other" }},
		{"shim_path", "shim differs from captured build context", func(c *BuildContext) { c.GoShim += "-other" }},
		{"shim_digest", "shim differs from captured build context", func(c *BuildContext) { c.Inputs = map[string]string{c.GoShim: "other"} }},
		{"missing_shim", "shim differs from captured build context", func(c *BuildContext) { c.GoShim = "" }},
		{"missing_shim_digest", "shim differs from captured build context", func(c *BuildContext) { c.Inputs = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := c
			tc.mutate(&bad)
			_, err := driverCommandEnvironment(t.Context(), bad, verified)
			want := "unsupported_test_build_configuration: " + tc.want
			if err == nil || err.Error() != want {
				t.Fatalf("identity mismatch not refused with %q: %v", want, err)
			}
			t.Log("WATCHED", err)
		})
	}
}

func testR27ReceiptDiagnostics(t *testing.T) {
	expected := []string{"SECRET_TOKEN=never-print-this-value", "PATH=/poison"}
	executed := replaceEnv(expected, realGoEnv, "/verified/go")
	c := BuildContext{GoSHA: "compiler"}
	args := []string{"test", "-c"}
	r := compileReceipt{ProgramSHA: c.GoSHA, Directory: "root", EnvironmentSHA: environmentDigest(executed), ExecutableSHA: "binary", Args: args}
	for _, field := range []string{"ProgramSHA", "Directory", "EnvironmentSHA", "Args", "ExecutableSHA"} {
		t.Run(field, func(t *testing.T) {
			bad := r
			env := executed
			switch field {
			case "ProgramSHA":
				bad.ProgramSHA = "other"
			case "Directory":
				bad.Directory = "other"
			case "EnvironmentSHA":
				env = expected
			case "Args":
				bad.Args = []string{"other"}
			case "ExecutableSHA":
				bad.ExecutableSHA = "other"
			}
			d, err := r27DescribeReceipt(c, bad, "root", env, executed, args, "binary")
			if err != nil {
				t.Fatal(err)
			}
			if len(d.Fields) != 1 || d.Fields[0] != field {
				t.Fatal("wrong differing receipt field")
			}
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "never-print-this-value") || strings.Contains(string(raw), "/verified/go") || strings.Contains(string(raw), "/poison") {
				t.Fatal("diagnostic leaked environment values")
			}
			if field == "EnvironmentSHA" && (len(d.EnvironmentKeys) != 1 || d.EnvironmentKeys[0] != realGoEnv) {
				t.Fatal("wrong differing environment keys")
			}
			t.Log("WATCHED safe differing field", field)
		})
	}
}
