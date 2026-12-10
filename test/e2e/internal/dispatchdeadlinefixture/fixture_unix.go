//go:build unix

package dispatchdeadlinefixture

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/bundledcache"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

type Artifacts struct{ Driver, Relay, Engine, Roster string }

func Build(t *testing.T) Artifacts {
	t.Helper()
	dir := t.TempDir()
	c := Config{Roster: filepath.Join(dir, "build-processes.jsonl")}
	artifacts := Artifacts{Roster: c.Roster}
	for _, entry := range []struct {
		name   string
		target *string
	}{
		{"driver", &artifacts.Driver}, {"relay", &artifacts.Relay}, {"engine", &artifacts.Engine},
	} {
		*entry.target = filepath.Join(dir, entry.name)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		cmd := exec.Command("go", "build", "-p", "2", "-o", *entry.target, "./test/e2e/testdata/dispatch-deadline-"+entry.name)
		cmd.Dir = e2eutil.FindRepoRoot()
		var output bytes.Buffer
		cmd.Stdout, cmd.Stderr = &output, &output
		child, err := Start(c, cmd, "build_"+entry.name)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := child.Stop(); err != nil {
				t.Error(err)
			}
		})
		err = Join(ctx, child)
		cancel()
		if err != nil {
			t.Fatalf("build %s: %v\n%s", entry.name, err, output.String())
		}
	}
	return artifacts
}

type Fixture struct {
	Config                Config
	Env                   []string
	Driver, Relay, Engine *Control
	DriverChild           *Child
	artifacts             Artifacts
	configPath            string
	children              []*Child
	outputs               []string
	once                  sync.Once
}

const poolWorkflow = `process: {name: dispatch-deadline}
initial: working
states:
 - {name: working, executor_action: implement}
 - {name: delivered, terminal: true, terminal_kind: success}
 - {name: in_progress}
transitions:
 - {from: working, to: [delivered]}
 - {from: delivered, to: [in_progress]}
 - {from: in_progress, to: [delivered]}
`

func New(t *testing.T, artifacts Artifacts, placement, hold string, smoke bool) *Fixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	evidence := t.TempDir()
	host, err := filepath.Abs(artifacts.Driver)
	if err != nil {
		t.Fatal(err)
	}
	f := &Fixture{artifacts: artifacts, Config: Config{Root: root, Host: host, Home: t.TempDir(), DB: filepath.Join(root, ".weft", "sdlc.db"), Log: filepath.Join(evidence, "frames.jsonl"), Roster: filepath.Join(evidence, "processes.jsonl"), Registry: os.Getenv("WEFT_E2E_DAEMON_REGISTRY"), RelayControl: filepath.Join(evidence, "relay"), DriverControl: filepath.Join(evidence, "driver"), EngineControl: filepath.Join(evidence, "engine"), EngineWitness: filepath.Join(evidence, "engine.json"), HoldMethod: hold, Smoke: smoke}}
	f.configPath = filepath.Join(evidence, "driver.json")
	// Registered first: diagnostics are read after all shutdown and PID checks.
	t.Cleanup(func() { f.Close(t); f.Log(t) })
	for _, dir := range []string{filepath.Join(root, ".weft"), f.Config.RelayControl, f.Config.DriverControl, f.Config.EngineControl} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{f.Config.RelayControl, f.Config.DriverControl, f.Config.EngineControl} {
		if err := CreateControl(dir); err != nil {
			t.Fatal(err)
		}
	}
	cache := t.TempDir()
	runtime := t.TempDir()
	runtime, err = filepath.EvalSymlinks(runtime)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	f.Config.RuntimeRoot = runtime
	bin := t.TempDir()
	engine := filepath.Join(bin, "dispatch-deadline-engine")
	copyFile(t, artifacts.Engine, engine)
	for _, name := range []string{"osascript", "notify-send", "security", "gh", "aws"} {
		mustWrite(t, filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0700)
	}
	f.Env = e2eutil.BuildTestEnv(f.Config.Home, f.Config.DB,
		"WEFT_HOME="+filepath.Join(f.Config.Home, ".weft"), "WEFT_RUNTIME_DIR="+runtime, "WEFT_BUNDLED_PLUGIN_CACHE="+cache,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "WEFT_PROJECT_ROOT=", "WEFT_WORKSPACE=", "WEFT_WORKER_CREDENTIAL=",
		"WEFT_API_KEY=", "WEFT_REFRESH_TOKEN=",
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "WEFT_MCP_DISABLE_STALENESS_CHECK=1")
	mustWrite(t, filepath.Join(f.Config.Home, ".weft", "config.json"), []byte(`{"mode":"basic"}`), 0600)
	// plugin list skips application boot and materializes through discovery,
	// without starting an unwrapped plugin. Execute only the verified E2E host.
	t.Logf("verified host version: %s", strings.TrimSpace(f.CLI(t, "--version")))
	f.CLI(t, "plugin", "list", "--output", "json")
	manifests, err := filepath.Glob(filepath.Join(bundledcache.OverrideRoot(cache), "weft-local", "*", "plugin.yaml"))
	if err != nil || len(manifests) != 1 {
		t.Fatalf("verified-host materialization: %v %v", manifests, err)
	}
	source := filepath.Dir(manifests[0])
	destination := filepath.Join(root, ".weft", "plugins", "weft-local")
	if err := os.CopyFS(destination, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	rawManifest, err := os.ReadFile(filepath.Join(destination, "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(rawManifest)
	if err != nil {
		t.Fatal(err)
	}
	relayBinary, err := plugin.ResolveBinary(manifest.Binary, destination)
	if err != nil {
		t.Fatal(err)
	}
	f.Config.Binary = relayBinary + ".real"
	if err := os.Rename(relayBinary, f.Config.Binary); err != nil { // #nosec G703 -- Both paths name the staged plugin executable copied into this test's private project.
		t.Fatal(err)
	}
	if err := os.Chmod(f.Config.Binary, 0700); err != nil {
		t.Fatal(err)
	}
	reference, err := plugin.BundledPayloadReference("weft-local")
	if err != nil {
		t.Fatal(err)
	}
	realBytes, err := os.ReadFile(f.Config.Binary)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(realBytes)
	if hex.EncodeToString(digest[:]) != reference.BinarySHA256 {
		t.Fatal("copied plugin differs from staged payload")
	}
	t.Logf("verified host=%s real weft-local sha256=%x project provider=%s", e2eutil.HeadBinary(t, "dispatch deadline attribution"), digest, destination)
	copyFile(t, artifacts.Relay, relayBinary)
	for _, path := range []string{relayBinary + ".json", engine + ".json", f.configPath} {
		if err := WriteConfig(path, f.Config); err != nil {
			t.Fatal(err)
		}
	}
	workflow := poolWorkflow
	if placement == "adhoc" {
		workflow = strings.Replace(workflow, " - {name: working, executor_action: implement}", " - name: working\n   executor_action: implement\n   execution: {engine: deadline-codex, model: deadline-fixture-model, session_affinity: working}", 1)
	}
	mustWrite(t, filepath.Join(root, ".weft", "process.yaml"), []byte(workflow), 0600)
	mustWrite(t, filepath.Join(root, ".weft", "daemon.yaml"), []byte(fmt.Sprintf("default_executor: deadline-codex\nexecutors:\n - name: deadline-codex\n   adapter: codex\n   binary_path: %q\n   model: deadline-fixture-model\n   sandbox: workspace-write\n   max_concurrent: 1\n", engine)), 0600)
	mustWrite(t, filepath.Join(root, ".gitignore"), []byte(".weft/*\n!.weft/process.yaml\n"), 0600)
	mustWrite(t, filepath.Join(root, "result.txt"), []byte("fixture base\n"), 0600)
	f.Run(t, "git", "init", "-b", "main")
	f.Run(t, "git", "add", ".")
	f.Run(t, "git", "-c", "user.name=Deadline Fixture", "-c", "user.email=deadline@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "deadline fixture base")
	project := f.CLI(t, "projects", "create", "--name", "dispatch deadline fixture")
	projectID := e2eutil.ExtractID(t, project)
	f.Config.Task = e2eutil.ExtractID(t, f.CLI(t, "tasks", "create", "--project-id", projectID, "--name", "dispatch deadline fixture", "--description", "Commit deadline-result.txt in the managed worktree.", "--acceptance-criteria", "A committed deadline-result.txt records the fixture result."))
	for _, path := range []string{relayBinary + ".json", engine + ".json", f.configPath} {
		if err := WriteConfig(path, f.Config); err != nil {
			t.Fatal(err)
		}
	}
	// Seed commands have joined. Runtime observations start with a clean trace.
	mustWrite(t, f.Config.Log, nil, 0600)
	return f
}

func mustWrite(t *testing.T, path string, raw []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil { // #nosec G703 -- Callers supply only paths beneath fixture-owned t.TempDir directories.
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, mode); err != nil { // #nosec G703 -- Callers supply only paths beneath fixture-owned t.TempDir directories.
		t.Fatal(err)
	}
}
func copyFile(t *testing.T, source, destination string) {
	t.Helper()
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, destination, raw, 0700)
}

func (f *Fixture) launch(t *testing.T, cmd *exec.Cmd, kind string) *Child {
	t.Helper()
	path := filepath.Join(filepath.Dir(f.configPath), fmt.Sprintf("%s-%d.log", kind, len(f.children)))
	output, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	stderrPath := path + ".stderr"
	stderr, err := os.Create(stderrPath)
	if err != nil {
		_ = output.Close()
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = output, stderr
	child, err := Start(f.Config, cmd, kind)
	if err != nil {
		_ = output.Close()
		_ = stderr.Close()
		e2eutil.RequireCommandSuccess(t, cmd.Args, "", "", err)
	}
	f.children = append(f.children, child)
	f.outputs = append(f.outputs, path, stderrPath)
	t.Cleanup(func() {
		if err := child.Stop(); err != nil {
			t.Error(err)
		}
		if err := output.Close(); err != nil {
			t.Error(err)
		}
		if err := stderr.Close(); err != nil {
			t.Error(err)
		}
	})
	return child
}

func (f *Fixture) command(t *testing.T, binary string, args ...string) (argv []string, stdout, stderr string, err error) {
	t.Helper()
	var cmd *exec.Cmd
	if binary == "git" {
		cmd = gitCommand(args...)
	} else {
		cmd = exec.Command(binary, args...)
	}
	cmd.Dir = f.Config.Root
	cmd.Env = f.Env
	index := len(f.outputs)
	child := f.launch(t, cmd, "command")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	err = Join(ctx, child)
	if err != nil {
		if stopErr := child.Stop(); stopErr != nil {
			t.Error(stopErr)
		}
	}
	raw, readErr := os.ReadFile(f.outputs[index])
	if readErr != nil {
		t.Fatal(readErr)
	}
	if err != nil {
		diagnostic, _ := os.ReadFile(f.outputs[index+1])
		return cmd.Args, string(raw), string(diagnostic), err
	}
	return cmd.Args, string(raw), "", nil
}

func (f *Fixture) Run(t *testing.T, binary string, args ...string) string {
	t.Helper()
	argv, out, stderr, err := f.command(t, binary, args...)
	e2eutil.RequireCommandSuccess(t, argv, out, stderr, err)
	return out
}
func (f *Fixture) CLI(t *testing.T, args ...string) string {
	t.Helper()
	return f.Run(t, e2eutil.HeadBinary(t, "Fixture.CLI"), args...)
}
func (f *Fixture) CLIResult(t *testing.T, args ...string) (string, error) {
	t.Helper()
	_, out, stderr, err := f.command(t, e2eutil.HeadBinary(t, "Fixture.CLIResult"), args...)
	if err != nil {
		return out + stderr, err
	}
	return out, nil
}

func (f *Fixture) StartDriver(t *testing.T) {
	t.Helper()
	cmd := exec.Command(f.artifacts.Driver, f.configPath)
	cmd.Dir = f.Config.Root
	cmd.Env = f.Env
	f.DriverChild = f.launch(t, cmd, "driver")
	var err error
	f.Driver, err = OpenControl(f.Config.DriverControl, false, f.DriverChild.Done)
	if err != nil {
		t.Fatal(err)
	}
	f.Relay, err = OpenControl(f.Config.RelayControl, false, f.DriverChild.Done)
	if err != nil {
		t.Fatal(err)
	}
	f.Engine, err = OpenControl(f.Config.EngineControl, false, f.DriverChild.Done)
	if err != nil {
		t.Fatal(err)
	}
	var ready DriverResult
	f.Call(t, f.Driver, "ready", "", &ready, 30*time.Second)
	if ready.Source != plugin.SourceProject {
		t.Fatalf("driver provider source=%q", ready.Source)
	}
	f.Call(t, f.Relay, "ready", "", nil, 5*time.Second)
}

func (f *Fixture) Call(t *testing.T, control *Control, op, key string, result any, timeout time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	if err := control.Call(ctx, op, key, result); err != nil {
		t.Fatalf("%s: %v", op, err)
	}
}

func (f *Fixture) Close(t *testing.T) {
	t.Helper()
	f.once.Do(func() {
		if f.Driver != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			// Unblock a fixture-controlled engine before asking dispatch to stop.
			if _, err := os.Stat(f.Config.EngineWitness); err == nil && f.Engine != nil {
				_ = f.Engine.Call(ctx, "stop", "", nil)
			}
			cancel()
			ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
			_ = f.Driver.Call(ctx, "stop", "", nil)
			cancel()
			if f.DriverChild != nil {
				ctx, cancel = context.WithTimeout(context.Background(), 6*time.Second)
				_ = Join(ctx, f.DriverChild)
				cancel()
			}
		}
		for i := len(f.children) - 1; i >= 0; i-- {
			if err := f.children[i].Stop(); err != nil {
				t.Error(err)
			}
		}
		for _, control := range []*Control{f.Driver, f.Relay, f.Engine} {
			if control != nil {
				control.Close()
			}
		}
		events, err := ReadEvents(f.Config.Roster)
		if err != nil {
			t.Error(err)
			return
		}
		seen := map[int]bool{}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		for _, event := range events {
			if seen[event.PID] {
				continue
			}
			seen[event.PID] = true
			if err := WaitGone(ctx, event.PID, event.Group); err != nil {
				t.Error(err)
			}
		}
	})
}

func (f *Fixture) Log(t *testing.T) {
	t.Helper()
	if !t.Failed() {
		return
	}
	for _, path := range append([]string{f.Config.Log, f.Config.Roster}, f.outputs...) {
		file, err := os.Open(path)
		if err != nil {
			t.Logf("%s: %v", path, err)
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(file, 64<<10))
		_ = file.Close()
		t.Logf("%s (bounded):\n%s\nread error=%v", path, raw, err)
	}
}

func (f *Fixture) Events(t *testing.T) []Event {
	t.Helper()
	events, err := ReadEvents(f.Config.Log)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func (f *Fixture) Witness(t *testing.T) EngineWitness {
	t.Helper()
	raw, err := os.ReadFile(f.Config.EngineWitness)
	if err != nil {
		t.Fatal(err)
	}
	var witness EngineWitness
	if err := json.Unmarshal(raw, &witness); err != nil {
		t.Fatal(err)
	}
	return witness
}
