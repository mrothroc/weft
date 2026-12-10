package sqliteguard_test

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(ownerFixtureMain(m.Run)) }

const ownerBuildEnv = "GO_WEFT_TEST_M0_OWNER_BUILD"

var ownerFixtureArtifact string

type ownerBuildSpec struct {
	Root, Output, Overlay, Fault, Target string
	Flags                                []string
}

func ownerHelperFlags(settings []debug.BuildSetting) ([]string, error) {
	race, tags := "false", ""
	for _, setting := range settings {
		switch setting.Key {
		case "-gcflags", "-asmflags", "-ldflags":
			return nil, fmt.Errorf("owner helper setup rejects compiler flag %s", setting.Key)
		case "-race":
			if setting.Value != "true" && setting.Value != "false" {
				return nil, errors.New("owner helper race mode invalid")
			}
			race = setting.Value
		case "-tags":
			tags = setting.Value
		}
	}
	flags := []string{"test", "-c", "-p", "1", "-race=" + race}
	values := strings.FieldsFunc(tags, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	slices.Sort(values)
	values = slices.Compact(values)
	if len(values) > 0 {
		flags = append(flags, "-tags="+strings.Join(values, ","))
	}
	return flags, nil
}
func ownerLegacyChild(args []string, getenv func(string) string) bool {
	selector := ""
	for i, arg := range args {
		if strings.HasPrefix(arg, "-test.run=") {
			selector = strings.TrimPrefix(arg, "-test.run=")
		}
		if arg == "-test.run" && i+1 < len(args) {
			selector = args[i+1]
		}
	}
	if selector == "^TestM0CohortChildProcess$" && getenv("COHORT_TEST_DIRECTORY") != "" {
		return true
	}
	marker := ""
	switch selector {
	case "^TestM0ProjectCensusNativeChild$":
		marker = "m0-native-child"
	case "^TestM0TwoRuntimeEnrollmentHelper$":
		marker = "m0-late-enrollment"
	case "^TestM0HandoffProviderProcess$":
		for _, arg := range args {
			if arg == "m0-handoff-park" {
				return true
			}
		}
		marker = "m0-handoff-provider"
	case "^TestM0OwnerProfilesProviderChild$":
		marker = "m0-owner-profile-provider"
	}
	if marker == "" {
		return false
	}
	for _, arg := range args {
		if arg == marker {
			return true
		}
	}
	return false
}
func ownerReadOverlay(path string) (map[string][]byte, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config struct{ Replace map[string]string }
	if err = json.Unmarshal(raw, &config); err != nil {
		return nil, err
	}
	result := map[string][]byte{}
	for source, replacement := range config.Replace {
		if !filepath.IsAbs(source) || !filepath.IsAbs(replacement) {
			return nil, errors.New("owner helper overlay paths must be absolute")
		}
		info, e := os.Lstat(replacement)
		if e != nil {
			return nil, e
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("owner helper overlay replacement is not regular")
		}
		result[source], err = os.ReadFile(replacement)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}
func ownerSetupTrace(stage string) {
	if path := os.Getenv("GO_WEFT_TEST_M0_SETUP_TRACE"); path != "" {
		root, err := os.OpenRoot(filepath.Dir(path))
		if err != nil {
			return
		}
		defer func() { _ = root.Close() }()
		file, err := root.OpenFile(filepath.Base(path), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err == nil {
			_, _ = fmt.Fprintln(file, stage)
			_ = file.Close()
		}
	}
}
func ownerRepoRoot() (string, error) {
	ownerSetupTrace("root")
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		return "", errors.New("owner helper source location unavailable")
	}
	for root := filepath.Dir(file); ; root = filepath.Dir(root) {
		if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
			return root, nil
		}
		if filepath.Dir(root) == root {
			return "", errors.New("owner helper repository root unavailable")
		}
	}
}
func ownerBuildChild(raw string) int {
	var cfg ownerBuildSpec
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if cfg.Fault == "stall" {
		fmt.Fprintln(os.Stderr, "owner helper setup stalled")
		_, _ = io.Copy(io.Discard, os.Stdin)
		return 1
	}
	if !filepath.IsAbs(cfg.Root) || !filepath.IsAbs(cfg.Output) {
		fmt.Fprintln(os.Stderr, "owner helper build paths invalid")
		return 1
	}
	return cliartifact.Run(cfg.Root, func() int {
		ownerSetupTrace("compiler")
		overlay, err := ownerReadOverlay(cfg.Overlay)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		target := cfg.Target
		if target == "" {
			target = "./plugins/weft-local/maintenancecompose"
		}
		binary, err := cliartifact.BuildArtifact(context.Background(), target, cfg.Flags, overlay, nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		raw, err := os.ReadFile(binary)
		if err == nil {
			directory, openErr := os.OpenRoot(filepath.Dir(cfg.Output))
			if openErr != nil {
				err = openErr
			} else {
				err = directory.WriteFile(filepath.Base(cfg.Output), raw, 0700)
				_ = directory.Close()
			}
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	})
}

type ownerSetupOutput struct {
	mu   sync.Mutex
	data []byte
}

func (o *ownerSetupOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if len(o.data) < 32768 {
		o.data = append(o.data, p[:min(n, 32768-len(o.data))]...)
	}
	return n, nil
}
func ownerRunBuild(ctx context.Context, cfg ownerBuildSpec, limit time.Duration, started func(*exec.Cmd)) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	raw, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^$")
	cmd.Env = append(os.Environ(), ownerBuildEnv+"="+string(raw))
	cmd.Dir = cfg.Root
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	var output ownerSetupOutput
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err = cmd.Start(); err != nil {
		_ = input.Close()
		return err
	}
	wait := sync.OnceValue(cmd.Wait)
	defer func() { cancel(); _ = input.Close(); _ = wait() }()
	if started != nil {
		started(cmd)
	}
	err = wait()
	if err != nil {
		return fmt.Errorf("owner helper setup failed: %w: %s", errors.Join(err, ctx.Err()), string(output.data))
	}
	return nil
}
func ownerFixtureMain(run func() int) int {
	if ownerLegacyChild(os.Args, os.Getenv) {
		return run()
	}
	if raw := os.Getenv(ownerBuildEnv); raw != "" {
		return ownerBuildChild(raw)
	}
	root, err := ownerRepoRoot()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		fmt.Fprintln(os.Stderr, "owner helper build information unavailable")
		return 1
	}
	flags, err := ownerHelperFlags(info.Settings)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ownerSetupTrace("environment")
	return runtimeenv.Run(func() int {
		scratch, err := os.MkdirTemp("", "m0-owner-build-*")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer func() { _ = os.RemoveAll(scratch) }()
		cfg := ownerBuildSpec{Root: root, Output: filepath.Join(scratch, "owner.test"), Flags: flags, Overlay: os.Getenv("GO_WEFT_TEST_M0_OWNER_OVERLAY")}
		if err = ownerRunBuild(context.Background(), cfg, 4*time.Minute, nil); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		ownerFixtureArtifact = cfg.Output
		if err = os.Setenv("GO_WEFT_TEST_M0_OWNER_BINARY", cfg.Output); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return run()
	})
}

func TestM0HelperBuildFlags(t *testing.T) {
	for _, v := range []struct {
		settings []debug.BuildSetting
		want     []string
	}{
		{nil, []string{"test", "-c", "-p", "1", "-race=false"}},
		{[]debug.BuildSetting{{Key: "-race", Value: "true"}, {Key: "-tags", Value: "zeta,alpha"}}, []string{"test", "-c", "-p", "1", "-race=true", "-tags=alpha,zeta"}},
		{[]debug.BuildSetting{{Key: "-overlay", Value: "not-a-compiler-flag"}}, []string{"test", "-c", "-p", "1", "-race=false"}},
	} {
		got, err := ownerHelperFlags(v.settings)
		if err != nil || !reflect.DeepEqual(got, v.want) {
			t.Fatal("owner helper build mode flags changed", got, v.want, err)
		}
	}
}
func TestM0HelperRejectsCompilerFlags(t *testing.T) {
	for _, flag := range []string{"-gcflags", "-asmflags", "-ldflags"} {
		for _, values := range [][]string{{"-N"}, {"./...=-N"}, {"all=-N", "./relative=-l"}} {
			settings := []debug.BuildSetting{}
			for _, value := range values {
				settings = append(settings, debug.BuildSetting{Key: flag, Value: value})
			}
			_, err := ownerHelperFlags(settings)
			if err == nil || !strings.Contains(err.Error(), "owner helper setup rejects compiler flag "+flag) {
				t.Fatal("owner helper compiler flags admitted", flag, values, err)
			}
		}
	}
}
func TestM0HelperLegacyChildModes(t *testing.T) {
	for _, v := range []struct {
		args []string
		env  map[string]string
	}{
		{[]string{"test", "-test.run=^TestM0CohortChildProcess$"}, map[string]string{"COHORT_TEST_DIRECTORY": "/fixture"}},
		{[]string{"test", "-test.run=^TestM0ProjectCensusNativeChild$", "--", "m0-native-child"}, nil},
		{[]string{"test", "-test.run=^TestM0TwoRuntimeEnrollmentHelper$", "--", "m0-late-enrollment", "{}"}, nil},
		{[]string{"test", "-test.run=^TestM0HandoffProviderProcess$", "--", "m0-handoff-provider", "{}"}, nil},
		{[]string{"test", "-test.run=^TestM0HandoffProviderProcess$", "--", "m0-handoff-park"}, nil},
		{[]string{"test", "-test.run=^TestM0OwnerProfilesProviderChild$", "--", "m0-owner-profile-provider", "{}"}, nil},
	} {
		if !ownerLegacyChild(v.args, func(k string) string { return v.env[k] }) {
			t.Fatal("owner helper legacy child mode missed", v.args)
		}
	}
	if ownerLegacyChild([]string{"test"}, func(string) string { return "" }) {
		t.Fatal("owner helper ordinary mode bypassed setup")
	}
}
func TestM0HelperOverlayInput(t *testing.T) {
	dir := t.TempDir()
	replacement := filepath.Join(dir, "replacement.go")
	source := filepath.Join(dir, "source.go")
	if err := os.WriteFile(replacement, []byte("package changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"Replace": map[string]string{source: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := ownerReadOverlay(path)
	if err != nil || string(got[source]) != "package changed\n" {
		t.Fatal("owner helper overlay input lost", got, err)
	}
	if _, err = ownerHelperFlags([]debug.BuildSetting{{Key: "-overlay", Value: path}}); err != nil {
		t.Fatal("owner helper overlay blocked by compiler rejection", err)
	}
}

func TestM0HelperSetupBound(t *testing.T) {
	root, err := ownerRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	var child *exec.Cmd
	err = ownerRunBuild(t.Context(), ownerBuildSpec{Root: root, Fault: "stall"}, 2*time.Second, func(cmd *exec.Cmd) { child = cmd })
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "owner helper setup stalled") || child == nil || child.ProcessState == nil {
		t.Fatal("owner helper setup deadline did not reap", err, child)
	}
}

func ownerBootstrapArtifact(t *testing.T, binary string) map[string]string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "db_path": filepath.Join(root, "provider", "sdlc.db"), "project_root": root, "worker_id": "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	var input bytes.Buffer
	if err = transport.NewWriter(&input).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "bootstrap", RequestID: "build-proof", Params: raw}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestM0OwnerFixtureHelper$")
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	cmd.Env = append(os.Environ(), "GO_WEFT_TEST_M0_OWNER_HELPER=1", "GO_WEFT_TEST_M0_OWNER_CONFIG={\"version\":1,\"mode\":\"bootstrap\"}")
	cmd.Stdin = &input
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("owner helper artifact bootstrap failed", err, stderr.String())
	}
	frame, err := transport.NewReader(bytes.NewReader(out)).ReadFrame()
	if err != nil {
		t.Fatal(err)
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		t.Fatal(err)
	}
	var result struct {
		BuildProbe    string            `json:"build_probe"`
		BuildSettings map[string]string `json:"build_settings"`
	}
	if err = json.Unmarshal(response.Result, &result); err != nil {
		t.Fatal(err)
	}
	if response.RequestID != "build-proof" || response.Error != nil {
		t.Fatal("owner helper artifact frame invalid", response)
	}
	result.BuildSettings["probe"] = result.BuildProbe
	return result.BuildSettings
}
func TestM0HelperBuildModes(t *testing.T) {
	binary := ownerFixtureArtifact
	actual, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	parent, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("parent build information unavailable")
	}
	settings := ownerBootstrapArtifact(t, binary)
	values := func(info *debug.BuildInfo) map[string]string {
		m := map[string]string{"-race": "false", "-tags": ""}
		for _, s := range info.Settings {
			m[s.Key] = s.Value
		}
		return m
	}
	want, got := values(parent), values(actual)
	normalize := func(v string) string {
		parts := strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
		slices.Sort(parts)
		return strings.Join(slices.Compact(parts), ",")
	}
	want["-tags"] = normalize(want["-tags"])
	got["-tags"] = normalize(got["-tags"])
	settings["-tags"] = normalize(settings["-tags"])
	for _, key := range []string{"-race", "-tags"} {
		if got[key] != want[key] || settings[key] != got[key] {
			t.Fatalf("owner helper build mode mismatch: %s parent=%q file=%q child=%q", strings.TrimPrefix(key, "-"), want[key], got[key], settings[key])
		}
	}
}
func TestM0HelperBuildOverlayBinding(t *testing.T) {
	root, err := ownerRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "plugins/weft-local/maintenancecompose/owner_fixture_test.go")
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	old := []byte(`const fixtureBuildProbe = "pristine"`)
	if bytes.Count(raw, old) != 1 {
		t.Fatal("owner helper overlay probe site not unique")
	}
	replacementDir := t.TempDir()
	replacement := filepath.Join(replacementDir, "helper.go")
	directory, err := os.OpenRoot(replacementDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	if err = directory.WriteFile("helper.go", bytes.Replace(raw, old, []byte(`const fixtureBuildProbe = "fault"`), 1), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(map[string]any{"Replace": map[string]string{source: replacement}})
	if err != nil {
		t.Fatal(err)
	}
	overlay := filepath.Join(t.TempDir(), "overlay.json")
	if err = os.WriteFile(overlay, config, 0600); err != nil {
		t.Fatal(err)
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("parent build information unavailable")
	}
	flags, err := ownerHelperFlags(info.Settings)
	if err != nil {
		t.Fatal(err)
	}
	cfg := ownerBuildSpec{Root: root, Output: filepath.Join(t.TempDir(), "owner.test"), Flags: flags, Overlay: overlay}
	if err = ownerRunBuild(t.Context(), cfg, 4*time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if ownerBootstrapArtifact(t, cfg.Output)["probe"] != "fault" {
		t.Fatal("provider helper overlay not compiled")
	}
}

func TestM0HelperLegacyReexec(t *testing.T) {
	root, err := ownerRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("parent build information unavailable")
	}
	flags, err := ownerHelperFlags(info.Settings)
	if err != nil {
		t.Fatal(err)
	}
	binaries := map[string]string{"sqlite": os.Args[0]}
	for name, target := range map[string]string{"maintenance": "./internal/daemon/maintenance", "inventory": "./internal/daemon/maintenance/m0inventory"} {
		cfg := ownerBuildSpec{Root: root, Output: filepath.Join(t.TempDir(), "child.test"), Target: target, Flags: flags}
		if err = ownerRunBuild(t.Context(), cfg, 4*time.Minute, nil); err != nil {
			t.Fatal(err)
		}
		binaries[name] = cfg.Output
	}
	for _, v := range []struct {
		name, kind, test, marker string
		bad                      bool
	}{
		{"native", "maintenance", "TestM0ProjectCensusNativeChild", "m0-native-child", false},
		{"cohort", "maintenance", "TestM0CohortChildProcess", "", false},
		{"profile", "maintenance", "TestM0OwnerProfilesProviderChild", "m0-owner-profile-provider", true},
		{"enrollment", "inventory", "TestM0TwoRuntimeEnrollmentHelper", "m0-late-enrollment", true},
		{"provider", "inventory", "TestM0HandoffProviderProcess", "m0-handoff-provider", true},
		{"park", "sqlite", "TestM0HandoffProviderProcess", "m0-handoff-park", false},
	} {
		t.Run(v.name, func(t *testing.T) {
			trace := filepath.Join(t.TempDir(), "trace")
			t.Setenv("GO_WEFT_TEST_M0_SETUP_TRACE", trace)
			ownerSetupTrace("positive")
			if data, e := os.ReadFile(trace); e != nil || string(data) != "positive\n" {
				t.Fatal("owner helper setup trace unavailable", e)
			}
			if err = os.Remove(trace); err != nil {
				t.Fatal(err)
			}
			args := []string{"-test.run=^" + v.test + "$"}
			if v.marker != "" {
				args = append(args, "--", v.marker)
			}
			if v.bad {
				args = append(args, "{")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binaries[v.kind], args...)
			execproc.ConfigureCommand(cmd)
			cmd.WaitDelay = execproc.CLIWaitDelay
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "PATH="+t.TempDir(), "HOME="+filepath.Join(t.TempDir(), "absent"), "WEFT_RUNTIME_ROOT="+filepath.Join(t.TempDir(), "absent-runtime"))
			if v.name == "cohort" {
				dir, e := filepath.EvalSymlinks(t.TempDir())
				if e != nil {
					t.Fatal(e)
				}
				if err = os.Chmod(dir, 0700); err != nil {
					t.Fatal(err)
				}
				cmd.Env = append(cmd.Env, "COHORT_TEST_DIRECTORY="+dir, "COHORT_TEST_INTENT={}", "COHORT_TEST_PARENT=unregistered")
				cmd.Stdin = strings.NewReader("u")
			}
			output, e := cmd.CombinedOutput()
			if _, traceErr := os.Stat(trace); !errors.Is(traceErr, os.ErrNotExist) {
				t.Fatal("owner helper child performed setup", string(output), traceErr)
			}
			if v.bad {
				if e == nil || !strings.Contains(string(output), "unexpected end of JSON input") {
					t.Fatal("owner helper legacy child did not reach original body", e, string(output))
				}
			} else if e != nil {
				t.Fatal("owner helper legacy child failed", e, string(output))
			}
			if cmd.ProcessState == nil {
				t.Fatal("owner helper legacy child was not reaped")
			}
		})
	}
}

func TestM0HelperSetupCompilerDescendants(t *testing.T) {
	if os.Getenv("WEFT_NATIVE_CENSUS_FULLHOST") != "1" {
		t.Skip("full-host census disabled: set WEFT_NATIVE_CENSUS_FULLHOST=1")
	}
	root, err := ownerRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("parent build information unavailable")
	}
	flags, err := ownerHelperFlags(info.Settings)
	if err != nil {
		t.Fatal(err)
	}
	tool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	probe := exec.CommandContext(t.Context(), tool, "env", "GOROOT")
	execproc.ConfigureCommand(probe)
	probe.WaitDelay = execproc.CLIWaitDelay
	toolRoot, err := probe.Output()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOCACHE", t.TempDir())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	retained := []execproc.ProcessIdentity{}
	var observation error
	cfg := ownerBuildSpec{Root: root, Output: filepath.Join(t.TempDir(), "owner.test"), Flags: flags}
	err = ownerRunBuild(ctx, cfg, 30*time.Second, func(cmd *exec.Cmd) {
		defer cancel()
		deadline := time.NewTimer(20 * time.Second)
		defer deadline.Stop()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			table, e := procidentity.CaptureIndependentTable(ctx)
			if e != nil {
				observation = e
				return
			}
			topology := []execproc.ProcessIdentity{}
			var leader execproc.ProcessIdentity
			for _, row := range table.Processes {
				topology = append(topology, row.Process)
				if row.Process.PID == cmd.Process.Pid {
					leader = row.Process
				}
			}
			if leader.PID == cmd.Process.Pid {
				owned, e := procidentity.VerifiedCensusAncestry([]execproc.ProcessIdentity{leader}, topology)
				if e != nil {
					observation = e
					return
				}
				compiler := false
				for _, row := range table.Processes {
					if !owned[row.Process.PID] {
						continue
					}
					for _, name := range []string{"compile", "asm", "link"} {
						expected, e := os.Stat(filepath.Join(strings.TrimSpace(string(toolRoot)), "pkg", "tool", runtime.GOOS+"_"+runtime.GOARCH, name))
						actual, other := os.Stat(row.Identity.Exe)
						if e == nil && other == nil && os.SameFile(expected, actual) {
							compiler = true
						}
					}
				}
				if compiler {
					for _, row := range table.Processes {
						if owned[row.Process.PID] {
							retained = append(retained, row.Process)
						}
					}
					return
				}
			}
			select {
			case <-ctx.Done():
				observation = ctx.Err()
				return
			case <-deadline.C:
				observation = errors.New("real compiler descendant not observed")
				return
			case <-tick.C:
			}
		}
	})
	if observation != nil || len(retained) < 2 || !errors.Is(err, context.Canceled) {
		t.Fatal("owner helper compiler observation unproven", observation, len(retained), err)
	}
	after, stop := context.WithTimeout(context.Background(), execproc.CLIWaitDelay)
	defer stop()
	for {
		table, e := procidentity.CaptureIndependentTable(after)
		if e != nil {
			t.Fatal("owner helper compiler cleanup census unavailable", e)
		}
		remaining := 0
		for _, row := range table.Processes {
			for _, old := range retained {
				if row.Process.PID == old.PID && row.Process.Birth == old.Birth {
					remaining++
				}
			}
		}
		if remaining == 0 {
			break
		}
		select {
		case <-after.Done():
			t.Fatal("owner helper setup retained compiler descendant", retained)
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Log("REACHED: real compiler descendants observed, group cancelled, setup joined, retained identities absent")
}

func TestM0HelperSetupComposition(t *testing.T) {
	root, err := ownerRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"internal/daemon/maintenance/internal/profiletest/artifact.go", "internal/daemon/maintenance/m0inventory/handoff_sessions_test.go", "internal/sqliteguard/maintenance_owner_fixture_test.go"} {
		source, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, decl := range source.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "ownerRunBuild" && fn.Name.Name != "OwnerRunBuild" {
				continue
			}
			calls := map[string]int{}
			wait := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if call, ok := n.(*ast.CallExpr); ok {
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok {
							calls[id.Name+"."+sel.Sel.Name]++
						}
					}
					if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "OnceValue" && len(call.Args) == 1 {
						if arg, ok := call.Args[0].(*ast.SelectorExpr); ok && arg.Sel.Name == "Wait" {
							wait = true
						}
					}
				}
				return true
			})
			found = calls["execproc.ConfigureCommand"] == 1 && calls["context.WithTimeout"] == 1 && calls["cmd.Start"] == 1 && wait
		}
		if !found {
			t.Fatal("owner helper setup ownership composition changed", name)
		}
	}
}

type ownerSelection struct {
	ParentContext context.Context           `json:"-"`
	CloseWithin   time.Duration             `json:"-"`
	OnJoin        func(*exec.Cmd, string)   `json:"-"`
	DBPath        string                    `json:"db_path"`
	ProjectRoot   string                    `json:"project_root"`
	Namespace     string                    `json:"namespace"`
	Plan          public.MaintenancePayload `json:"plan"`
	WorkerID      string                    `json:"worker_id,omitempty"`
	Fault         string                    `json:"fault,omitempty"`
	ReadyWithin   time.Duration             `json:"-"`
}
type ownerDiagnostics struct {
	mu   sync.Mutex
	data []byte
}

func (o *ownerDiagnostics) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := len(p)
	if len(o.data) < 32768 {
		o.data = append(o.data, p[:min(n, 32768-len(o.data))]...)
	}
	return n, nil
}
func (o *ownerDiagnostics) String() string { o.mu.Lock(); defer o.mu.Unlock(); return string(o.data) }
func ownerCommand(ctx context.Context, mode string, selected ownerSelection) (*exec.Cmd, error) {
	binary := os.Getenv("GO_WEFT_TEST_M0_OWNER_BINARY")
	if !filepath.IsAbs(binary) || filepath.Base(binary) != "owner.test" {
		return nil, errors.New("owner helper artifact unavailable")
	}
	selected.Plan.Data = append([]byte(nil), selected.Plan.Data...)
	raw, err := json.Marshal(struct {
		Version int    `json:"version"`
		Mode    string `json:"mode"`
		ownerSelection
	}{1, mode, selected})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^TestM0OwnerFixtureHelper$") // #nosec G702 -- executes the owner helper test binary that TestMain built; the absolute path is validated (filepath.IsAbs, base owner.test) and the argv is a fixed -test.run selector, never a shell.
	cmd.Env = append(os.Environ(), "GO_WEFT_TEST_M0_OWNER_HELPER=1", "GO_WEFT_TEST_M0_OWNER_CONFIG="+string(raw))
	execproc.ConfigureCommand(cmd)
	cmd.WaitDelay = execproc.CLIWaitDelay
	return cmd, nil
}
func ownerBootstrap(ctx context.Context, path, root, worker string) (string, error) {
	return ownerBootstrapCall(ctx, ownerSelection{DBPath: path, ProjectRoot: root, WorkerID: worker}, 30*time.Second)
}
func ownerBootstrapCall(ctx context.Context, selected ownerSelection, limit time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd, err := ownerCommand(ctx, "bootstrap", selected)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(map[string]any{"version": 1, "db_path": selected.DBPath, "project_root": selected.ProjectRoot, "worker_id": selected.WorkerID})
	if err != nil {
		return "", err
	}
	var input bytes.Buffer
	if err = transport.NewWriter(&input).WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "bootstrap", RequestID: "owner-bootstrap", Params: raw}); err != nil {
		return "", err
	}
	cmd.Stdin = &input
	var output, stderr ownerDiagnostics
	cmd.Stdout = &output
	cmd.Stderr = &stderr
	defer func() {
		if selected.OnJoin != nil {
			selected.OnJoin(cmd, stderr.String())
		}
	}()
	// Run owns Start/Wait and the phase deadline includes successful join.
	if err = cmd.Run(); err != nil {
		return "", fmt.Errorf("owner helper bootstrap failed: %w stderr=%s", errors.Join(err, ctx.Err()), stderr.String())
	}
	frame, err := transport.NewReader(strings.NewReader(output.String())).ReadFrame()
	if err != nil {
		return "", err
	}
	var response transport.Response
	if err = json.Unmarshal(frame, &response); err != nil {
		return "", err
	}
	var result struct {
		Version        int    `json:"version"`
		Namespace      string `json:"namespace"`
		TerminalClosed bool   `json:"terminal_closed"`
	}
	if err = json.Unmarshal(response.Result, &result); err != nil {
		return "", err
	}
	if response.Type != transport.TypeResponse || response.RequestID != "owner-bootstrap" || response.Error != nil || result.Version != 1 || result.Namespace == "" || !result.TerminalClosed {
		return "", errors.New("owner helper bootstrap acknowledgement invalid")
	}
	return result.Namespace, nil
}
func ownerReadiness(ctx context.Context, limit time.Duration, stop func(), exchange func() error) error {
	if limit == 0 {
		limit = 20 * time.Second
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	done := make(chan error, 1)
	go func() { done <- exchange() }()
	select {
	case err := <-done:
		if err != nil {
			stop()
		}
		return err
	case <-ctx.Done():
		stop()
		<-done
		return ctx.Err()
	case <-timer.C:
		stop()
		<-done
		return errors.New("owner helper readiness deadline")
	}
}
func ownerLegacyServe(ctx context.Context, selected ownerSelection) error {
	cmd, err := ownerCommand(ctx, "serve", selected)
	if err != nil {
		return err
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func TestM0HelperBootstrapClient(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "provider", "sdlc.db")
	namespace, err := ownerBootstrap(t.Context(), path, root, "fixture")
	if err != nil || namespace == "" {
		t.Fatal("owner helper bootstrap client failed", err, namespace)
	}
	if _, err = os.Stat(path); err != nil {
		t.Fatal("owner helper bootstrap did not initialize", err)
	}
}

func TestM0ArtifactPersistenceByOwner(t *testing.T) {
	requireM0FullHost(t)
	for _, owner := range []string{"native", "provider"} {
		t.Run(owner, func(t *testing.T) {

			f := newHandoffFixture(t, true)
			prepared := f.prepare(t)
			f.provider.expectedH16 = owner == "provider"
			reached := false
			err := m0inventory.BeginM0Handoff(t.Context(), prepared, func(native, provider m0inventory.M0Endpoint, n, p public.MaintenanceResult) error {
				if n.Session.Target.OwnerID != "native-history" || p.Session.Target.OwnerID != "provider" || n.Session.Target == p.Session.Target || len(n.Checkpoints) != 3 || len(p.Checkpoints) != 1 || len(n.Receipts) != 1 || len(p.Receipts) != 1 {
					t.Fatal("four observations did not bind two owner sessions", n, p)
				}
				for _, result := range []public.MaintenanceResult{n, p} {
					for _, head := range result.Checkpoints {
						if head.Sequence != 0 {
							t.Fatal("initial source head was not zero")
						}
					}
				}
				if f.provider.starts != 2 || f.provider.joins != 1 {
					t.Fatal("provider was alive at final census or not restarted")
				}
				all := append(handoffExportAll(t, native, n, f.provider.sources...), handoffExportAll(t, provider, p, f.provider.sources...)...)
				for _, endpoint := range []struct {
					port    m0inventory.M0Endpoint
					session public.MaintenanceSession
				}{{native, n.Session}, {provider, p.Session}} {
					if (owner == "native") != (endpoint.session.Target.OwnerID == "native-history") {
						continue
					}
					// P09.Call routes Progress to the real CurrentSession/Execute, never ReadInventory.
					request := public.MaintenanceRequest{Version: 1, Session: endpoint.session, OperationID: "hb-h16-evidence-prepare", Mode: "prepare", Inputs: all, Commands: []public.MaintenanceCommand{}}
					result, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceProgress, request)
					if e != nil {
						return fmt.Errorf("complete data-plus-proof staging rejected: %w", e)
					}
					if len(result.Commands) != 1 || !result.SnapshotRequired || len(result.RequiredSources) != 4 {
						t.Fatal("unprepared handoff command accepted", result)
					}
					recover := handoffState(endpoint.session, "hb-h16-evidence-prepare")
					original, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceSessionState, recover)
					if e != nil {
						return e
					}
					if !reflect.DeepEqual(result.Commands, original.Commands) || !reflect.DeepEqual(result.RequiredSources, original.RequiredSources) || !reflect.DeepEqual(result.Receipts, original.Receipts) || result.SnapshotRequired != original.SnapshotRequired {
						t.Fatal("lost preparation reply changed original command")
					}
					command := result.Commands[0]
					if !m0H16Predicate(command.OperationID) {
						t.Fatal("issued apply operation missed H16 predicate", command.OperationID)
					}
					apply := public.MaintenanceRequest{Version: 1, Session: endpoint.session, OperationID: command.OperationID, Mode: "apply", Inputs: []public.MaintenanceExport{}, Commands: []public.MaintenanceCommand{command}}
					applied, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceProgress, apply)
					if e != nil {
						return e
					}
					if len(applied.Receipts) != 1 || applied.Receipts[0].OperationID != apply.OperationID || applied.Session != endpoint.session {
						t.Fatal("selected owner apply binding changed")
					}
					t.Logf("REACHED: H16 owner=%s apply-returned", owner)

					recovered, e := endpoint.port.Call(t.Context(), public.MethodMaintenanceSessionState, handoffState(endpoint.session, apply.OperationID))
					if e != nil {
						return e
					}
					if len(recovered.Receipts) != 1 || recovered.Receipts[0].OperationID != apply.OperationID || recovered.Session != endpoint.session {
						t.Fatal("selected owner recovery binding changed")
					}
					t.Logf("REACHED: H16 owner=%s recovery-returned", owner)

					if len(applied.Receipts) != 1 || reflect.DeepEqual(applied.Receipts[0].BeforeCheckpoints, applied.Receipts[0].AfterCheckpoints) {
						t.Fatal("apply did not advance a checkpoint")
					}
					t.Logf("REACHED: H16 owner=%s persistence-oracle", owner)

					if !reflect.DeepEqual(applied.Receipts, recovered.Receipts) || !reflect.DeepEqual(recovered.Receipts[0].AfterCheckpoints, recovered.Checkpoints) {
						t.Fatal("committed receipt and checkpoint diverged")
					}
					t.Logf("REACHED: H16 owner=%s persistence-verified", owner)

				}
				reached = true
				t.Logf("REACHED: selected owner %s real apply/recovery and persistence oracle", owner)
				return nil
			})
			if err != nil {
				t.Fatal(handoffCensusDiagnostic(err))
			}
			if !reached {
				t.Fatal("handoff assertion not reached")
			}
			if f.provider.starts != f.provider.joins {
				t.Fatal("provider process not joined")
			}

		})
	}
}

func TestM0HelperBootstrapAcks(t *testing.T) {
	for _, fault := range []string{"", "withhold-bootstrap-ack", "malformed-bootstrap-ack"} {
		t.Run(fault, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			var child *exec.Cmd
			var diagnostic string
			t.Cleanup(func() {
				if child != nil && child.ProcessState == nil {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
			})
			selection := ownerSelection{DBPath: filepath.Join(root, "provider", "sdlc.db"), ProjectRoot: root, WorkerID: "acks", Fault: fault, OnJoin: func(cmd *exec.Cmd, stderr string) { child = cmd; diagnostic = stderr }}
			limit := 3 * time.Second
			if strings.HasPrefix(fault, "withhold") {
				limit = time.Second
			}
			ns, err := ownerBootstrapCall(t.Context(), selection, limit)
			if child == nil || child.ProcessState == nil {
				t.Fatal("owner helper bootstrap timeout did not join", err)
			}
			if fault == "" {
				if err != nil || ns == "" {
					t.Fatal("owner helper available bootstrap failed", err)
				}
				return
			}
			if strings.HasPrefix(fault, "withhold") {
				if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(diagnostic, "OWNER_FIXTURE_FAULT_READY fault="+fault) {
					t.Fatal("owner helper bootstrap deadline bypassed", err, diagnostic)
				}
			} else if err == nil || !strings.Contains(err.Error(), "bootstrap acknowledgement invalid") {
				t.Fatal("owner helper malformed acknowledgement admitted", err)
			}
		})
	}
}
func TestM0HelperReadinessAcks(t *testing.T) {
	for _, fault := range []string{"", "withhold-init-ack", "malformed-init-ack"} {
		t.Run(fault, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "provider", "sdlc.db")
			ns, err := ownerBootstrap(t.Context(), path, root, "acks")
			if err != nil {
				t.Fatal(err)
			}
			var child *exec.Cmd
			var diagnostic string
			t.Cleanup(func() {
				if child != nil && child.ProcessState == nil {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
			})
			process := handoffProcess{t: t, selected: ownerSelection{DBPath: path, ProjectRoot: root, Namespace: ns, Fault: fault, ReadyWithin: time.Second, OnJoin: func(cmd *exec.Cmd, stderr string) { child = cmd; diagnostic = stderr }}}
			called := false
			err = process.WithEndpoint(t.Context(), func(m0inventory.M0Endpoint) error { called = true; return nil })
			if child == nil || child.ProcessState == nil {
				t.Fatal("owner helper readiness timeout did not join", err)
			}
			if fault == "" {
				if err != nil || !called {
					t.Fatal("owner helper available readiness failed", err)
				}
				return
			}
			if strings.HasPrefix(fault, "withhold") {
				if err == nil || !strings.Contains(err.Error(), "owner helper readiness deadline") || !strings.Contains(diagnostic, "OWNER_FIXTURE_FAULT_READY fault="+fault) {
					t.Fatal("owner helper readiness deadline bypassed", err, diagnostic)
				}
			} else if err == nil || called || !strings.Contains(err.Error(), "provider readiness acknowledgement unavailable") {
				t.Fatal("owner helper malformed acknowledgement admitted", err, called)
			}
		})
	}
}

func ownerQueryProcess(t *testing.T) (handoffProcess, public.MaintenanceRequest) {
	t.Helper()

	t.Setenv("WEFT_WORKER_CREDENTIAL", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	if err = os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "provider", "sdlc.db")
	namespace, err := ownerBootstrap(t.Context(), path, root, "query-fixture")
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	raw, err := json.Marshal(map[string]any{"version": 2, "purpose": "ownership-transfer", "migration_id": "query-fixture", "source_fingerprint": "", "mapping_digest": "", "mappings": []any{map[string]any{"source_identity": identity, "source_root": root, "destination_namespace": namespace, "destination_root": root, "aliases": []string{}, "missing_reference_policy": "preserve-orphans"}}})
	if err != nil {
		t.Fatal(handoffCensusDiagnostic(err))
	}
	payload := public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	target := public.MaintenanceTarget{OwnerID: "provider", StoreID: namespace, Root: root}
	request := public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: target, Plan: public.MaintenancePlanRef{PlanID: "query-fixture", Digest: payload.Digest, ManifestDigest: public.MaintenanceBytesDigest(nil)}, SessionID: "query-fixture", Epoch: "0", PrincipalID: fmt.Sprintf("uid:%d", os.Geteuid())}, Payload: payload, Prepare: true, Limit: 64, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}}
	process := handoffProcess{t: t, selected: ownerSelection{DBPath: path, ProjectRoot: root, Namespace: namespace, Plan: payload}, target: target, discovery: request}
	return process, request
}

func TestM0HelperResponseBinding(t *testing.T) {
	process, request := ownerQueryProcess(t)
	err := process.WithEndpoint(t.Context(), func(port m0inventory.M0Endpoint) error {
		actual, err := port.Call(t.Context(), public.MethodMaintenanceSessionState, request)
		if err != nil {
			return err
		}
		original := port.(*handoffEndpoint).lastResponse
		for _, kind := range []string{"original", "correlation", "shape"} {
			t.Run(kind, func(t *testing.T) {
				reply := original
				reply.Result = append(json.RawMessage(nil), original.Result...)
				if kind == "correlation" {
					reply.RequestID = "wrong"
				}
				if kind == "shape" {
					reply.Result = json.RawMessage(`{}`)
				}
				var wire bytes.Buffer
				if err = transport.NewWriter(&wire).WriteFrame(reply); err != nil {
					t.Fatal(err)
				}
				replay := handoffEndpoint{writer: transport.NewWriter(io.Discard), reader: transport.NewReader(&wire), next: port.(*handoffEndpoint).next - 1}
				got, err := replay.Call(t.Context(), public.MethodMaintenanceSessionState, request)
				switch kind {
				case "original":
					if err != nil || !reflect.DeepEqual(got, actual) {
						t.Fatal("owner helper response original rejected", err)
					}
				case "correlation":
					if err == nil || !strings.Contains(err.Error(), "framed request binding changed") {
						t.Fatal("owner helper response correlation admitted", err)
					}
				case "shape":
					if err == nil || !strings.Contains(err.Error(), "maintenance_shape") {
						t.Fatal("owner helper response shape admitted", err)
					}
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestM0HelperAbsoluteLaunch(t *testing.T) {
	binary := os.Getenv("GO_WEFT_TEST_M0_OWNER_BINARY")
	cmd, err := ownerCommand(t.Context(), "serve", ownerSelection{})
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cmd.Path) || cmd.Path != binary || cmd.Args[0] != binary {
		t.Fatalf("helper launch path is not absolute: path=%q argv0=%q want=%q", cmd.Path, cmd.Args[0], binary)
	}
}

func TestM0HelperMarkerLifetime(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	body = body[strings.Index(body, "func TestM0ArtifactPersistenceByOwner("):]
	body = body[:strings.Index(body, "\nfunc ")]
	if strings.Index(body, "f.provider.expectedH16 =") < strings.Index(body, "prepared := f.prepare(t)") {
		t.Fatal("helper persistence evidence armed during preparation")
	}
}
func TestM0HelperMarkerChannel(t *testing.T) {
	process, request := ownerQueryProcess(t)
	process.selected.Fault = "marker-channel"
	process.expectedH16 = true
	err := process.WithEndpoint(t.Context(), func(port m0inventory.M0Endpoint) error {
		_, err := port.Call(t.Context(), public.MethodMaintenanceSessionState, request)
		return err
	})
	if err != nil {
		t.Fatal("helper marker channel lost evidence", err)
	}
}
