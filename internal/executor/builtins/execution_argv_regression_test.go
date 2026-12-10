//go:build darwin || linux

package builtins

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
)

type legacyArgvCase struct {
	Surface string
	Adapter string
	Model   *string
	Skip    bool
	Args    []string
	Stdin   string
	Cwd     string
}

// Expectations are frozen literals. Only fixture filesystem roots are normalized.
// In-process codex records $WORKSPACE as cwd because the launch must honor -C.
// Worker opencode records -- before the leading-dash prompt to end option parsing.
func TestLegacyBuiltinArgvBothSurfaces(t *testing.T) {
	data, err := os.ReadFile("testdata/legacy_argv.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Stdin map[string]string
		Cases []legacyArgvCase
	}
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for i, tc := range golden.Cases {
		t.Run(fmt.Sprintf("%s/%s/%02d", tc.Surface, tc.Adapter, i), func(t *testing.T) {
			root, binary := legacyRecorder(t, tc.Adapter)
			workspace := filepath.Join(root, "workspace with spaces")
			project := filepath.Join(root, "project")
			for _, dir := range []string{workspace, project} {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if tc.Skip {
				if err := os.WriteFile(filepath.Join(project, ".mcp.json"), []byte(`{"mcpServers":{}}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			surface := SurfaceInProcess
			if tc.Surface == "worker" {
				surface = SurfaceWorker
			} else if tc.Surface != "inprocess" {
				t.Fatalf("unknown surface %q", tc.Surface)
			}
			registry := executor.NewExecutorRegistry()
			Register(registry, Options{Surface: surface, ProjectRoot: project, SkipPermissions: tc.Skip, Verbosity: coreexecutor.VerbosityQuiet, LookPath: func(string) (string, error) { return binary, nil }})
			cfg := executor.ExecutorConfig{Name: tc.Adapter, Adapter: tc.Adapter, MaxConcurrent: 1}
			if tc.Model != nil {
				cfg.Model = *tc.Model
			}
			if err := registry.LoadFromConfig([]executor.ExecutorConfig{cfg}); err != nil {
				t.Fatal(err)
			}
			adapter, err := registry.Create(tc.Adapter, "")
			if err != nil {
				t.Fatal(err)
			}
			legacyExecute(t, adapter, workspace)
			inherited, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			normalize := strings.NewReplacer(workspace, "$WORKSPACE", project, "$PROJECT", inherited, "$INHERITED")
			args, stdin, cwd := legacyReadRecording(t, root)
			for i := range args {
				args[i] = normalize.Replace(args[i])
			}
			if !reflect.DeepEqual(args, tc.Args) {
				t.Errorf("argv = %#v; want %#v", args, tc.Args)
			}
			wantStdin, ok := golden.Stdin[tc.Stdin]
			if !ok {
				t.Fatalf("unknown stdin fixture %q", tc.Stdin)
			}
			if stdin != wantStdin {
				t.Errorf("stdin = %q; want %q", stdin, wantStdin)
			}
			if got := normalize.Replace(cwd); got != tc.Cwd {
				t.Errorf("cwd = %q; want %q", got, tc.Cwd)
			}
		})
		seen[tc.Surface+"/"+tc.Adapter]++
	}
	for _, surface := range []string{"inprocess", "worker"} {
		for _, name := range executor.BuiltinAdapterNames {
			if seen[surface+"/"+name] != 4 {
				t.Errorf("%s/%s needs four literal cases", surface, name)
			}
		}
	}
}

func TestLegacyStdioFactoryArgvControl(t *testing.T) {
	for _, model := range []string{"", "fixture:high"} {
		t.Run("model="+model, func(t *testing.T) {
			root, binary := legacyRecorder(t, "stdio")
			adapter, err := stdio.NewFactory()(executor.ExecutorConfig{BinaryPath: binary, Args: []string{"literal token", "--", "-leading"}, Model: model})
			if err != nil {
				t.Fatal(err)
			}
			legacyExecute(t, adapter, root)
			args, stdin, cwd := legacyReadRecording(t, root)
			if want := []string{"literal token", "--", "-leading"}; !reflect.DeepEqual(args, want) {
				t.Errorf("argv = %#v; want %#v", args, want)
			}
			const want = "{\"action\":\"execute\",\"task_id\":\"fixture\",\"quest\":{\"task\":{\"id\":\"fixture\",\"title\":\"Fixture\",\"description\":\"- fixture prompt with spaces\",\"status\":\"queued\",\"priority\":\"normal\"},\"process\":{\"current_state\":\"\",\"available_transitions\":null,\"gate_requirements\":null},\"context\":{\"knowledge\":null},\"verification\":null}}\n"
			if stdin != want {
				t.Errorf("stdin = %q; want %q", stdin, want)
			}
			if cwd != root {
				t.Errorf("cwd = %q; want %q", cwd, root)
			}
		})
	}
}

func legacyRecorder(t *testing.T, adapter string) (string, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	reply := `printf '%s\n' '{"type":"result","subtype":"success","result":"fixture complete"}'` + "\n"
	switch adapter {
	case "pi":
		reply = executortest.PiStreamScript(executortest.PiSuccess("fixture complete"))
	case "stdio":
		reply = `printf '%s\n' '{"action":"complete","task_id":"fixture","evidence":[]}'` + "\n"
	}
	script := `#!/bin/sh
set -eu
LEGACY_CAPTURE='` + strings.ReplaceAll(root, "'", "'\\''") + `'
printf '%s\000' "$@" > "$LEGACY_CAPTURE/argv"
pwd -P > "$LEGACY_CAPTURE/cwd"
cat > "$LEGACY_CAPTURE/stdin"
` + reply
	for _, name := range append(append([]string{}, executor.BuiltinAdapterNames...), "recorder") {
		if name == "codex" || name == "recorder" {
			executortest.WriteFakeEngine(t, filepath.Join(bin, name), script)
		} else {
			executortest.WriteFakeExecutable(t, filepath.Join(bin, name), script)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Every launched executable is a fixture; no engine configuration is read.
	t.Setenv("HOME", root)
	if _, err := exec.LookPath("claude"); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(bin, "recorder")
}

func legacyExecute(t *testing.T, adapter executor.Executor, workspace string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	quest := &executor.Quest{Task: executor.TaskIdentity{ID: "fixture", Title: "Fixture", Description: "- fixture prompt with spaces", Status: "queued", Priority: "normal"}}
	events, err := adapter.Execute(ctx, workspace, quest)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for event := range events {
		count++
		if failure, ok := event.(executor.FailedEvent); ok {
			t.Fatalf("fake execution failed: %+v", failure)
		}
	}
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
	if count == 0 {
		t.Fatal("fake execution produced no events")
	}
}

func legacyReadRecording(t *testing.T, root string) ([]string, string, string) {
	t.Helper()
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	raw := read("argv")
	if !strings.HasSuffix(raw, "\x00") {
		t.Fatalf("argv recording has no terminator: %q", raw)
	}
	return strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00"), read("stdin"), strings.TrimSuffix(read("cwd"), "\n")
}
