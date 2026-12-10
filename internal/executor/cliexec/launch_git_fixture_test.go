package cliexec

import (
	"bytes"
	"context"
	"debug/buildinfo"
	"embed"
	"errors"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor/executortest"
)

var gitMetadataHelper string
var gitFixtureGoBinary, gitFixtureGoRoot string

// Resolve before fixtures replace PATH/HOME, following the existing Go-env
// fixture pattern. There is no shared Go toolchain resolver in testutil.
func resolveGitFixtureGo(ctx context.Context) error {
	goBinary, err := exec.LookPath("go")
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, goBinary, "env", "GOROOT")
	cmd.Env = append(os.Environ(), "GO_TELEMETRY_CHILD=2")
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("resolve Git fixture Go toolchain: %w", err)
	}
	root := strings.TrimSpace(string(out))
	if !filepath.IsAbs(root) {
		return fmt.Errorf("Go reported nonabsolute GOROOT")
	}
	gitFixtureGoRoot = root
	gitFixtureGoBinary = filepath.Join(root, "bin", "go")
	return nil
}

// BEGIN fixture source input
// Go hashes every helper source into the parent test binary's build inputs.
// Consume these bytes too, so the helper can never be built from drifting files.
//
//go:embed all:testdata/gitmetadata
var embeddedGitSources embed.FS

func gitHelperSources() fs.FS { return embeddedGitSources }

// END fixture source input

func fixtureChild(args []string, mode string) bool {
	if mode != "1" {
		return false
	}
	for _, arg := range args {
		if arg == "-test.run=^TestLaunchPATHLookupHelper$" {
			return true
		}
	}
	return false
}

func fixtureAllowance(original time.Duration, started, now time.Time) (time.Duration, error) {
	if original == 0 {
		return 0, nil
	} // Explicitly disabled by the caller.
	remaining := original - now.Sub(started)
	if remaining <= 0 {
		return 0, fmt.Errorf("Git fixture exhausted package timeout")
	}
	return remaining, nil
}

func runGitFixtureTests(m *testing.M) (code int) {
	if fixtureChild(os.Args[1:], os.Getenv("WEFT_PATH_LOOKUP_HELPER")) {
		return m.Run()
	}
	flag.Parse()
	original, err := time.ParseDuration(flag.Lookup("test.timeout").Value.String())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	started := time.Now()
	if _, err := fixtureAllowance(original, started, started); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	ctx := context.Background()
	if original > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, started.Add(original))
		defer cancel()
	}
	if err := resolveGitFixtureGo(ctx); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	owned, err := os.MkdirTemp("", "weft-git-helper-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(owned); err != nil {
			fmt.Fprintln(os.Stderr, "Git fixture cleanup:", err)
			code = 1
		}
	}()
	helper, err := buildGitFixture(ctx, owned)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Git fixture setup:", err)
		return 1
	}
	gitMetadataHelper = helper
	defer func() { gitMetadataHelper = "" }()
	if testing.Verbose() {
		fmt.Fprintf(os.Stderr, "Git fixture: one non-race build/warmup, toolchain=%s elapsed=%s\n", runtime.Version(), time.Since(started))
	}
	remaining, err := fixtureAllowance(original, started, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := flag.Set("test.timeout", remaining.String()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}

// The optional lock is supplied only by the shared-M1 implementation session.
// Nested builds/tests must obey the same admission rule as their outer command.
func awaitFixtureGo(ctx context.Context) error {
	path := os.Getenv("WEFT_M1_LOCK_STATE")
	if path == "" {
		return ctx.Err()
	}
	lock, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	for {
		data, err := lock.ReadFile(filepath.Base(path))
		if err != nil {
			return err
		}
		fields := strings.Fields(string(data))
		if len(fields) >= 3 {
			stamp, parseErr := time.Parse(time.RFC3339, fields[1])
			load, loadErr := strconv.ParseFloat(strings.TrimPrefix(fields[2], "load1="), 64)
			age := time.Since(stamp)
			if fields[0] == "FREE" && parseErr == nil && loadErr == nil && age >= 0 && age < time.Minute && load <= 40 {
				// The lock's sampled load can lag a sudden load spike.
				out, err := exec.CommandContext(ctx, "python3", "-c", "import os; print(os.getloadavg()[0])").Output()
				if err != nil {
					return err
				}
				current, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
				if err != nil {
					return err
				}
				if current <= 40 {
					return ctx.Err()
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func helperInventory(source fs.FS) (map[string][]byte, error) {
	stdlib, err := os.OpenRoot(filepath.Join(gitFixtureGoRoot, "src"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = stdlib.Close() }()
	files := make(map[string][]byte)
	err = fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == "." || path == "testdata" || path == "testdata/gitmetadata" {
			if !entry.IsDir() {
				return fmt.Errorf("helper source directory is not regular: %s", path)
			}
			return nil
		}
		if !strings.HasPrefix(path, "testdata/gitmetadata/") {
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type() != 0 || strings.Contains(strings.TrimPrefix(path, "testdata/gitmetadata/"), "/") || !strings.HasSuffix(path, ".go") || strings.HasPrefix(entry.Name(), ".") || strings.HasPrefix(entry.Name(), "_") {
			return fmt.Errorf("unsupported helper source: %s", path)
		}
		data, err := fs.ReadFile(source, path)
		if err != nil {
			return err
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, data, parser.ParseComments)
		if err != nil {
			return err
		}
		if parsed.Name.Name != "main" || strings.Contains(string(data), "//go:") || strings.Contains(string(data), "// +build") {
			return fmt.Errorf("nonportable helper source: %s", path)
		}
		for _, imp := range parsed.Imports {
			name, err := strconv.Unquote(imp.Path.Value)
			if err != nil || !fs.ValidPath(name) || name == "C" || strings.Contains(strings.Split(name, "/")[0], ".") {
				return fmt.Errorf("nonstandard helper import: %s", imp.Path.Value)
			}
			info, err := stdlib.Stat(filepath.FromSlash(name))
			if err != nil || !info.IsDir() {
				return fmt.Errorf("nonstandard helper import: %s", imp.Path.Value)
			}
		}
		// Build constraints and platform filename suffixes require an explicit redesign.
		name := strings.TrimSuffix(entry.Name(), ".go")
		if strings.Contains(name, "_") {
			return fmt.Errorf("conditional helper filename: %s", path)
		}
		files[path] = data
		return nil
	})
	if err == nil && len(files) == 0 {
		err = fmt.Errorf("empty helper source set")
	}
	return files, err
}

func equalHelperSources(want map[string][]byte, live fs.FS) error {
	got, err := helperInventory(live)
	if err != nil {
		return err
	}
	if len(want) != len(got) {
		return fmt.Errorf("helper source inventory drift")
	}
	for path, data := range want {
		if !bytes.Equal(data, got[path]) {
			return fmt.Errorf("helper source bytes drift: %s", path)
		}
	}
	return nil
}

func snapshotHelper(dir string, sources map[string][]byte) ([]string, error) {
	var paths []string
	for path, data := range sources {
		out := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(out, data, 0400); err != nil {
			return nil, err
		}
		paths = append(paths, out)
	}
	sort.Strings(paths)
	return paths, nil
}

func validateHelperBuild(info *debug.BuildInfo) error {
	if info.GoVersion != runtime.Version() {
		return fmt.Errorf("helper toolchain mismatch: %s", info.GoVersion)
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" && setting.Value == "true" {
			return fmt.Errorf("race-instrumented Git fixture")
		}
	}
	return nil
}

func helperBuildArgs(binary string, sources []string) []string {
	return append([]string{"build", "-race=false", "-buildvcs=false", "-o", binary}, sources...)
}

func buildGitFixture(ctx context.Context, owned string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	sources, err := helperInventory(gitHelperSources())
	if err != nil {
		return "", err
	}
	if err := equalHelperSources(sources, os.DirFS(".")); err != nil {
		return "", err
	}
	snapshot := filepath.Join(owned, "source")
	paths, err := snapshotHelper(snapshot, sources)
	if err != nil {
		return "", err
	}
	binary := filepath.Join(owned, "gitmetadata")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if err := awaitFixtureGo(ctx); err != nil {
		return "", err
	}
	if err := equalHelperSources(sources, os.DirFS(snapshot)); err != nil {
		return "", err
	}
	result := execproc.Run(execproc.WithoutValues(ctx), execproc.Spec{Binary: gitFixtureGoBinary, Args: helperBuildArgs(binary, paths), WaitDelay: execproc.CLIWaitDelay, Env: []string{"GO_TELEMETRY_CHILD=2"}})
	if result.Class != execproc.Success {
		return "", fmt.Errorf("build non-race Git fixture: %v: %s", result.Err, result.Stderr)
	}
	if err := equalHelperSources(sources, os.DirFS(snapshot)); err != nil {
		return "", err
	}
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		return "", err
	}
	if err := validateHelperBuild(info); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	result = execproc.Run(execproc.WithoutValues(ctx), execproc.Spec{Binary: binary, Args: []string{"--fixture-warmup"}, Dir: owned, WaitDelay: execproc.CLIWaitDelay})
	if result.Class != execproc.Success {
		return "", fmt.Errorf("warm Git fixture: %v", result.Err)
	}
	return binary, nil
}

func TestLaunchGitFixtureNonRace(t *testing.T) {
	f := newLaunchGitFixture(t, "modern")
	helper := gitMetadataHelper
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(git)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(script), self) {
		t.Fatal("Git fixture re-executes the parent test binary; race builds pay exit sleep per probe")
	}
	info, err := buildinfo.ReadFile(gitMetadataHelper)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" && setting.Value == "true" {
			t.Fatal("Git fixture is race-instrumented")
		}
	}
	if err := validateHelperBuild(info); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(gitMetadataHelper) == filepath.Dir(self) {
		t.Fatal("helper not privately owned")
	}
	t.Setenv("GORACE", "history_size=2 strip_path_prefix='private path'")
	result := execproc.Run(execproc.WithoutValues(t.Context()), execproc.Spec{Binary: gitMetadataHelper, Args: []string{"--fixture-info"}, Dir: t.TempDir(), Timeout: launchGitBudget})
	if result.Class != execproc.Success || result.Stdout != runtime.Version()+"\n"+os.Getenv("GORACE")+"\n" {
		t.Fatalf("helper changed GORACE or toolchain: %+v", result)
	}
	executortest.WriteFakeEngine(t, f.engine, "#!/bin/sh\nprintf '%s' \"$GORACE\"\n")
	result = Run(t.Context(), Invocation{Binary: f.engine, Dir: f.root, EnvAllowlist: []string{"PATH", "GORACE"}})
	if result.Class != execproc.Success || result.Stdout != os.Getenv("GORACE") || gitMetadataHelper != helper {
		t.Fatalf("engine GORACE or shared helper changed: %+v", result)
	}
}

func TestLaunchGitFixtureSetup(t *testing.T) {
	start := time.Unix(100, 0)
	for _, elapsed := range []time.Duration{time.Second, 2 * time.Second, 3 * time.Second} {
		remaining, err := fixtureAllowance(2*time.Second, start, start.Add(elapsed))
		if (err != nil) != (elapsed >= 2*time.Second) || (err == nil && remaining != time.Second) {
			t.Fatalf("setup allowance %s: %s %v", elapsed, remaining, err)
		}
	}
	if remaining, err := fixtureAllowance(0, start, start.Add(time.Hour)); err != nil || remaining != 0 {
		t.Fatal("explicitly disabled timeout changed")
	}
	if !fixtureChild([]string{"-test.run=^TestLaunchPATHLookupHelper$"}, "1") || fixtureChild(nil, "1") || fixtureChild([]string{"-test.run=^TestLaunchPATHLookupHelper$"}, "") {
		t.Fatal("helper-only bypass widened")
	}
	for _, info := range []*debug.BuildInfo{{GoVersion: "stale"}, {GoVersion: runtime.Version(), Settings: []debug.BuildSetting{{Key: "-race", Value: "true"}}}} {
		if validateHelperBuild(info) == nil {
			t.Fatal("accepted stale/race helper build metadata")
		}
	}
	args := strings.Join(helperBuildArgs("private-output", []string{"b.go", "a.go"}), " ")
	if !strings.Contains(args, "-race=false -buildvcs=false -o private-output b.go a.go") {
		t.Fatal(args)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := t.TempDir()
	if _, err := buildGitFixture(ctx, dir); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled setup proceeded: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatal("canceled setup created artifacts")
	}
}

func TestLaunchGitFixtureSources(t *testing.T) {
	const path = "testdata/gitmetadata/main.go"
	data := []byte("package main\nfunc main() {}\n")
	sources := map[string][]byte{path: data}
	for _, kind := range []string{"matching", "changed", "missing", "extra", "symlink", "nested", "asset", "module", "cgo", "nonstandard", "embed"} {
		t.Run(kind, func(t *testing.T) {
			live := fstest.MapFS{path: &fstest.MapFile{Data: data}}
			switch kind {
			case "changed":
				live[path].Data = []byte("package main\nfunc main() { panic(1) }\n")
			case "missing":
				delete(live, path)
			case "extra":
				live["testdata/gitmetadata/extra.go"] = &fstest.MapFile{Data: []byte("package main\n")}
			case "symlink":
				live[path].Mode = fs.ModeSymlink
			case "nested":
				live["testdata/gitmetadata/nested/extra.go"] = &fstest.MapFile{Data: data}
			case "asset":
				live["testdata/gitmetadata/asset"] = &fstest.MapFile{Data: data}
			case "module":
				live["testdata/gitmetadata/go.mod"] = &fstest.MapFile{Data: data}
			case "cgo":
				live[path].Data = []byte("package main\nimport \"C\"\n")
			case "nonstandard":
				live[path].Data = []byte("package main\nimport \"fixtureonly\"\n")
			case "embed":
				live[path].Data = []byte("package main\n//go:embed asset\nvar data string\n")
			}
			if err := equalHelperSources(sources, live); (err == nil) != (kind == "matching") {
				t.Fatalf("%s source admission: %v", kind, err)
			}
		})
	}
	dir := t.TempDir()
	sources["testdata/gitmetadata/extra.go"] = []byte("package main\n")
	paths, err := snapshotHelper(dir, sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || !sort.StringsAreSorted(paths) || filepath.Base(paths[0]) != "extra.go" {
		t.Fatalf("snapshot file list: %v", paths)
	}
	if err := equalHelperSources(sources, os.DirFS(dir)); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm()&0222 != 0 {
			t.Fatal("snapshot is writable", err)
		}
	}
	if err := os.WriteFile(paths[0], []byte("package main\n// drift\n"), 0400); err == nil {
		if equalHelperSources(sources, os.DirFS(dir)) == nil {
			t.Fatal("snapshot drift not detected")
		}
	}
}

func TestLaunchGitFixtureWorkspaceCopy(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("native symlink fixture")
	}
	sourcePath, targetPath := t.TempDir(), t.TempDir()
	source, err := os.OpenRoot(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	for _, dir := range []string{"kept", ".lane", ".weft"} {
		if err := source.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := source.WriteFile(dir+"/file", []byte(dir), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := source.WriteFile(".git", []byte("gitdir: operator-state"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Symlink("kept/file", "link"); err != nil {
		t.Fatal(err)
	}
	outsidePath := t.TempDir()
	outside, err := os.OpenRoot(outsidePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = outside.Close() }()
	if err := outside.WriteFile("outside", []byte("external witness"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := source.Symlink(filepath.Join(outsidePath, "outside"), "outside-link"); err != nil {
		t.Fatal(err)
	}
	if err := copyFixtureWorkspace(sourcePath, targetPath); err != nil {
		t.Fatal(err)
	}
	target, err := os.OpenRoot(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = target.Close() }()
	if data, err := target.ReadFile("link"); err != nil || string(data) != "kept" {
		t.Fatalf("in-root symlink copy: %q %v", data, err)
	}
	if link, err := target.Readlink("link"); err != nil || link != "kept/file" {
		t.Fatalf("symlink flattened: %q %v", link, err)
	}
	for _, name := range []string{".git", ".lane", ".weft"} {
		if _, err := target.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("copied excluded %s: %v", name, err)
		}
	}
	if _, err := target.ReadFile("outside-link"); err == nil || os.IsNotExist(err) {
		t.Fatal("copied symlink escaped destination root")
	}
	if err := target.WriteFile("kept/file", []byte("private mutation"), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := source.ReadFile("kept/file"); err != nil || string(data) != "kept" {
		t.Fatalf("copy shares source data: %q %v", data, err)
	}
}

// This deliberately does not have the TestLaunch prefix: repeated launch stress
// runs must not recursively repeat a compiler-cache experiment.
func TestGitMetadataHelperCacheInvalidation(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("shell Git fixture")
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	for _, embedded := range []bool{true, false} {
		t.Run(fmt.Sprintf("embed=%t", embedded), func(t *testing.T) {
			copyRoot := filepath.Join(t.TempDir(), "workspace")
			if err := copyFixtureWorkspace(root, copyRoot); err != nil {
				t.Fatal(err)
			}
			copyRoot, err = filepath.EvalSymlinks(copyRoot)
			if err != nil {
				t.Fatal(err)
			}
			files, err := os.OpenRoot(copyRoot)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = files.Close() }()
			const fixtureFile = "internal/executor/cliexec/launch_git_fixture_test.go"
			if !embedded {
				data, err := files.ReadFile(fixtureFile)
				if err != nil {
					t.Fatal(err)
				}
				text := strings.ReplaceAll(string(data), "\t\"embed\"\n", "")
				begin := strings.Index(text, "// BEGIN fixture source input\n")
				end := strings.Index(text, "// END fixture source input\n")
				if begin < 0 || end < begin {
					t.Fatal("source-loader control anchors absent")
				}
				text = text[:begin] + "func gitHelperSources() fs.FS { return os.DirFS(\".\") }\n" + text[end+len("// END fixture source input\n"):]
				if err := files.WriteFile(fixtureFile, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
			}
			home := t.TempDir()
			env := fixtureCacheEnv(os.Environ(), copyRoot, cache, home)
			run := func() (string, int) {
				t.Helper()
				if err := awaitFixtureGo(t.Context()); err != nil {
					t.Fatal(err)
				}
				args := []string{"test", "-json", "-run", "^TestLaunchLegacyGitCompletion$", "./internal/executor/cliexec"}
				cmd := exec.CommandContext(t.Context(), gitFixtureGoBinary, args...)
				cmd.Dir, cmd.Env = copyRoot, env
				out, err := cmd.CombinedOutput()
				code := 0
				if err != nil {
					if exit, ok := err.(*exec.ExitError); ok {
						code = exit.ExitCode()
					} else {
						t.Fatal(err)
					}
				}
				t.Logf("$ GOFLAGS=-p=2 GOCACHE=%s go %s\nexit=%d\n%s", cache, strings.Join(args, " "), code, out)
				return string(out), code
			}
			baseline := func() {
				t.Helper()
				out, code := run()
				if code != 0 || !strings.Contains(out, `"Test":"TestLaunchLegacyGitCompletion"`) {
					t.Fatalf("executed semantic PASS prerequisite failed: %d\n%s", code, out)
				}
				out, code = run()
				if code != 0 || !strings.Contains(out, "(cached)") {
					t.Fatalf("cached PASS prerequisite inconclusive: %d\n%s", code, out)
				}
			}
			expectMutation := func() {
				t.Helper()
				out, code := run()
				if embedded {
					if code == 0 || strings.Contains(out, "(cached)") || !strings.Contains(out, "legacy no-pushurl repository did not complete") || !strings.Contains(out, `"Action":"fail","Package":"wefthq.dev/weft/internal/executor/cliexec","Test":"TestLaunchLegacyGitCompletion"`) {
						t.Fatalf("helper-only mutation did not execute a semantic failure (stale cached PASS): exit=%d\n%s", code, out)
					}
				} else if code != 0 || !strings.Contains(out, "(cached)") {
					t.Fatalf("no-embed red control did not return cached PASS: %d\n%s", code, out)
				}
			}
			baseline()
			const helper = "internal/executor/cliexec/testdata/gitmetadata/main.go"
			original, err := files.ReadFile(helper)
			if err != nil {
				t.Fatal(err)
			}
			mutated := strings.Replace(string(original), `fmt.Print(version)`, `fmt.Print("malformed-version\n" + version)`, 1)
			if mutated == string(original) {
				t.Fatal("helper mutation anchor absent")
			}
			if err := files.WriteFile(helper, []byte(mutated), 0600); err != nil {
				t.Fatal(err)
			}
			expectMutation()
			if err := files.WriteFile(helper, original, 0600); err != nil {
				t.Fatal(err)
			}
			baseline()
			const extra = "internal/executor/cliexec/testdata/gitmetadata/extra.go"
			if err := files.WriteFile(extra, []byte("package main\nfunc init() { fixtureVersionOverride = \"malformed-version\\n\" }\n"), 0600); err != nil {
				t.Fatal(err)
			}
			expectMutation()
		})
	}
}

func fixtureCacheEnv(inherited []string, root, cache, home string) []string {
	remove := map[string]bool{"GOCACHE": true, "HOME": true, "USERPROFILE": true, "GOWORK": true, "GOFLAGS": true, "WEFT_RUNTIME_DIR": true, "GO_WEFT_TEST_ISOLATED": true, "WEFT_HOME": true, "WEFT_BUNDLED_PLUGIN_CACHE": true, "GO_TELEMETRY_CHILD": true, "GOPROXY": true, "GOSUMDB": true}
	var env []string
	for _, entry := range inherited {
		key, _, _ := strings.Cut(entry, "=")
		if !remove[key] {
			env = append(env, entry)
		}
	}
	return append(env, "GOFLAGS=-p=2", "GOCACHE="+cache, "HOME="+home, "USERPROFILE="+home, "GOWORK="+filepath.Join(root, "go.work"), "GO_TELEMETRY_CHILD=2", "GOPROXY=off", "GOSUMDB=off")
}

func copyFixtureWorkspace(root, target string) error {
	source, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	if err := os.MkdirAll(target, 0700); err != nil {
		return err
	}
	destination, err := os.OpenRoot(target)
	if err != nil {
		return err
	}
	defer func() { _ = destination.Close() }()
	return fs.WalkDir(source.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".lane", ".weft", ".agents", ".codex", ".aws", "node_modules":
				return filepath.SkipDir
			}
			return destination.MkdirAll(path, 0700)
		}
		if entry.Name() == ".git" {
			return nil
		} // Worktree .git is a pointer file.
		if entry.Type()&os.ModeSymlink != 0 {
			link, err := source.Readlink(path)
			if err != nil {
				return err
			}
			return destination.Symlink(link, path)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported workspace entry: %s", path)
		}
		data, err := source.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return destination.WriteFile(path, data, info.Mode().Perm())
	})
}
