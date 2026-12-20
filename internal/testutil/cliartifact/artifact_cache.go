package cliartifact

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/internal/testutil/ownedtemp"
)

// Only compiler artifacts are package-scoped. Invocation inputs and fixture
// environments are captured separately for every command/test scope.
type artifactCache struct {
	sync.Mutex
	compileMu         sync.Mutex
	proofs            driverProofCache
	enrollmentOverlay enrollmentFixture
	enrollmentWAL     enrollmentFixture
	root, dir, source string
	env               []string
	paths             map[string]string
	builds            map[string]int
	sharedCache       string
	dirOnce           sync.Once
	dirRelease        func() error
	dirError          error
	sourceOnce        sync.Once
	sourceError       error
}

var artifacts artifactCache
var processSlots chan struct{}

func runWithArtifacts(root string, run func() int) int {
	root, err := filepath.Abs(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() {
		if artifacts.dirRelease != nil {
			_ = artifacts.dirRelease()
		}
	}()
	defer writeProofMetrics(root)
	artifacts.root = root
	artifacts.env = os.Environ()
	artifacts.paths = map[string]string{}
	artifacts.builds = map[string]int{}
	processSlots = make(chan struct{}, min(4, runtime.GOMAXPROCS(0)))
	return run()
}

func artifactKey(target string, flags []string, overlay map[string][]byte, warm []string) string {
	return artifactKeyEnvironment(target, flags, overlay, warm, artifacts.env)
}
func artifactKeyEnvironment(target string, flags []string, overlay map[string][]byte, warm, environment []string) string {
	if tagged, err := hostBuildFlags(context.Background(), artifacts.root, target, flags, environment); err == nil {
		flags = tagged
	}
	return effectiveArtifactKey(target, flags, overlay, warm, environment)
}

func effectiveArtifactKey(target string, flags []string, overlay map[string][]byte, warm, environment []string) string {
	if len(overlay) == 0 {
		overlay = nil
	}
	if len(warm) == 0 {
		warm = nil
	}

	artifacts.sourceOnce.Do(func() {
		dir, err := artifactDirectory()
		if err != nil {
			artifacts.sourceError = err
			return
		}

		var git sourceGit
		if c, handoffErr := readBuildHandoff(); handoffErr == nil {
			git = c.SourceGit
		} else {
			git, err = captureSourceGit(filepath.Join(dir, "source-home"))
		}
		if err != nil {
			artifacts.sourceError = err
			return
		}
		names, err := git.names(context.Background(), artifacts.root)
		if err != nil {
			artifacts.sourceError = err
			return
		}
		hash := sha256.New()
		for _, name := range strings.Split(string(names), "\x00") {
			if name == "" {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(artifacts.root, name))
			if err != nil {
				artifacts.sourceError = err
				return
			}
			_, _ = hash.Write([]byte(name))
			_, _ = hash.Write(raw)
		}
		payload := filepath.Join(artifacts.root, "internal/plugin/bundled/staged/weft-local/bin/weft-local")
		if raw, err := os.ReadFile(payload); err == nil {
			_, _ = hash.Write(raw)
		}
		artifacts.source = artifacts.dir + fmt.Sprintf("/%x", hash.Sum(nil))
	})
	flagInputs := map[string][]byte{}
	if strings.HasSuffix(target, ".go") {
		if raw, err := os.ReadFile(target); err == nil {
			flagInputs[target] = raw
		}
	}
	for n, flag := range flags {
		name, path, joined := strings.Cut(flag, "=")
		name = strings.TrimPrefix(strings.TrimPrefix(name, "-"), "-")
		if name == "modfile" || name == "overlay" {
			if !joined {
				if n+1 >= len(flags) {
					continue
				}
				path = flags[n+1]
			}
			raw, err := os.ReadFile(path)
			if err == nil {
				flagInputs[path] = raw
			}
			if name == "modfile" {
				sum := strings.TrimSuffix(path, ".mod") + ".sum"
				if raw, err := os.ReadFile(sum); err == nil {
					flagInputs[sum] = raw
				}
			}
		}
	}
	raw, err := json.Marshal(struct {
		Target, Source, Toolchain, Platform string
		Flags, Env, Warm                    []string
		Overlay, FlagInputs                 map[string][]byte
	}{target, artifacts.source, runtime.Version(), runtime.GOOS + "/" + runtime.GOARCH, flags, compilerEnvironmentKey(environment), warm, overlay, flagInputs})
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func artifactDirectory() (string, error) {
	artifacts.dirOnce.Do(func() {
		artifacts.dir, artifacts.dirRelease, artifacts.dirError = ownedtemp.Create("cli-artifacts-")
	})
	return artifacts.dir, artifacts.dirError
}

// The lock covers compilation, publication and warmup. Failures never enter
// paths: every dependent caller observes an error and later requests can retry.
func buildArtifact(ctx context.Context, target string, flags []string, overlay map[string][]byte, warm []string) (string, error) {
	return buildArtifactEnvironment(ctx, target, flags, overlay, warm, artifacts.env)
}
func buildArtifactEnvironment(ctx context.Context, target string, flags []string, overlay map[string][]byte, warm, environment []string) (string, error) {
	flags, err := hostBuildFlags(ctx, artifacts.root, target, flags, environment)
	if err != nil {
		return "", err
	}
	key := effectiveArtifactKey(target, flags, overlay, warm, environment)
	if artifacts.sourceError != nil {
		return "", artifacts.sourceError
	}
	lookup := func() string { artifacts.Lock(); defer artifacts.Unlock(); return artifacts.paths[key] }
	if path := lookup(); path != "" {
		return path, nil
	}
	defer lockCompile("artifact", target, overlayNames(overlay))()
	if path := lookup(); path != "" {
		return path, nil
	}
	dir, err := os.MkdirTemp(artifacts.dir, "build-*")
	if err != nil {
		return "", err
	}
	success := false
	defer func() {
		if !success {
			_ = os.RemoveAll(dir)
		}
	}()
	args := append([]string(nil), flags...)
	if len(overlay) > 0 {
		names := make([]string, 0, len(overlay))
		for name := range overlay {
			names = append(names, name)
		}
		sort.Strings(names)
		// Go matches overlay paths against package directories resolved
		// through symlinks, so a relative name is keyed on the physical root.
		physical, err := filepath.EvalSymlinks(artifacts.root)
		if err != nil {
			return "", err
		}
		replacement := map[string]string{}
		for n, name := range names {
			source := name
			if !filepath.IsAbs(source) {
				source = filepath.Join(physical, source)
			}
			copied := filepath.Join(dir, fmt.Sprintf("overlay-%d.go", n))
			if err := os.WriteFile(copied, overlay[name], 0600); err != nil {
				return "", err
			}
			replacement[source] = copied
		}
		raw, err := json.Marshal(struct{ Replace map[string]string }{replacement})
		if err != nil {
			return "", err
		}
		path := filepath.Join(dir, "overlay.json")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			return "", err
		}
		args = append(args, "-overlay", path)
	}
	binary := filepath.Join(dir, "fixture")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	args = append(args, "-o", binary, target)
	artifacts.Lock()
	artifacts.builds[key]++
	proofMetrics.compiles.Add(1)
	artifacts.Unlock()
	cmd := ownedGoCommand(ctx, args...)
	cmd.Dir = artifacts.root
	cmd.Env = append([]string(nil), environment...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s: %w\n%s", target, err, out)
	}
	if isHostBuild(target, flags) {
		if err := e2ehost.VerifyBinary(binary); err != nil {
			return "", err
		}
	}
	if len(warm) > 0 {
		cmd := exec.CommandContext(ctx, binary, warm...)
		cmd.Env = append([]string(nil), environment...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("warm %s: %w\n%s", target, err, out)
		}
	}
	artifacts.Lock()
	artifacts.paths[key] = binary
	artifacts.Unlock()
	success = true
	return binary, nil
}
func sharedArtifact(t *testing.T, target string, flags []string, overlay map[string][]byte, warm []string) string {
	t.Helper()
	path, err := buildArtifact(t.Context(), target, flags, overlay, warm)
	if err != nil {
		t.Fatal(err)
	}
	return path
}
func sharedHost(t *testing.T) string {
	t.Helper()
	return sharedArtifact(t, "./cmd/weft", []string{"build"}, nil, nil)
}
func parallelProcessParent(t *testing.T) { t.Helper(); t.Parallel() }
func parallelProcess(t *testing.T) {
	t.Helper()
	t.Parallel()
	processSlots <- struct{}{}
	t.Cleanup(func() { <-processSlots })
}

// Materialization policy remains owned by plugin. The cache is immutable to
// opted-in consumers; each child still performs the ordinary verification.
func warmStorageCache(t *testing.T) string {
	t.Helper()
	artifacts.Lock()
	defer artifacts.Unlock()
	if artifacts.sharedCache != "" {
		return artifacts.sharedCache
	}
	if _, err := plugin.MaterializeBundled(nil); err != nil {
		t.Fatal(err)
	}
	// runtimeenv owns this per-run override; it is never an operator cache.
	for _, entry := range artifacts.env {
		if strings.HasPrefix(entry, "WEFT_BUNDLED_PLUGIN_CACHE=") {
			artifacts.sharedCache = strings.TrimPrefix(entry, "WEFT_BUNDLED_PLUGIN_CACHE=")
		}
	}
	if artifacts.sharedCache == "" {
		t.Fatal("runtimeenv did not isolate bundled cache")
	}
	return artifacts.sharedCache
}
func storageCacheEligible(name string) bool {
	for _, segment := range []string{"initialized-store-selection", "canonical-without-marker", "non-init-git-characterization", "mcp-installed-"} {
		if strings.Contains(name, "/"+segment) {
			return true
		}
	}
	return false
}

// isFixtureCompileCommand keeps already-built children and non-compile Go
// commands out of the package's compiler queue.
func isFixtureCompileCommand(cmd *exec.Cmd) bool {
	if cmd == nil || len(cmd.Args) < 2 {
		return false
	}
	executable := cmd.Path
	if executable == "" {
		executable = cmd.Args[0]
	}
	name := filepath.Base(executable)
	if runtime.GOOS == "windows" {
		name = strings.TrimSuffix(strings.ToLower(name), ".exe")
	}
	return name == "go" && (cmd.Args[1] == "build" || cmd.Args[1] == "test")
}

func runFixtureCompile(cmd *exec.Cmd) ([]byte, error) {
	if !isFixtureCompileCommand(cmd) {
		command := "<nil>"
		if cmd != nil {
			command = cmd.String()
		}
		return nil, fmt.Errorf("refusing fixture compile command %s: expected go build or go test", command)
	}
	target, overlay := commandTarget(cmd.Args)
	defer lockCompile("fixture", target, overlay)()
	return cmd.CombinedOutput()
}

// Retain each caller's original setup, failure assertions and executable path.
// Only compilation is shared; callers receive their own mutable file copy.
func runSharedCompile(ctx context.Context, command *exec.Cmd) ([]byte, error) {
	if command.Err != nil {
		return nil, command.Err
	}
	args := append([]string(nil), command.Args[1:]...)
	if len(args) < 2 {
		return nil, fmt.Errorf("incomplete Go artifact command")
	}
	directory := command.Dir
	if directory == "" {
		var err error
		directory, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	abs, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	directory = abs
	flags := []string{}
	output := ""
	overlay := map[string][]byte{}
	for n := 0; n < len(args)-1; n++ {
		arg := args[n]
		if arg == "-o" {
			n++
			output = args[n]
			continue
		}
		if arg == "-overlay" {
			n++
			path := args[n]
			if !filepath.IsAbs(path) {
				path = filepath.Join(directory, path)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			var config struct{ Replace map[string]string }
			if err := json.Unmarshal(raw, &config); err != nil {
				return nil, err
			}
			for source, replacement := range config.Replace {
				raw, err := os.ReadFile(replacement)
				if err != nil {
					return nil, err
				}
				overlay[source] = raw
			}
			continue
		}
		flags = append(flags, arg)
	}
	target := args[len(args)-1]
	if !filepath.IsAbs(target) {
		target = filepath.Join(directory, target)
	}
	if relative, err := filepath.Rel(artifacts.root, target); err == nil && !strings.HasPrefix(relative, "..") {
		target = "./" + filepath.ToSlash(relative)
	}
	if output == "" {
		return nil, fmt.Errorf("go artifact has no private output")
	}
	environment := command.Env
	if environment == nil {
		environment = artifacts.env
	}
	path, err := buildArtifactEnvironment(ctx, target, flags, overlay, nil, environment)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	output = sharedCompileOutputPath(directory, output)
	state, err := os.OpenRoot(filepath.Dir(output))
	if err != nil {
		return nil, err
	}
	defer func() { _ = state.Close() }()
	if err := execproc.WriteExecutableIn(state, filepath.Base(output), raw, 0700); err != nil {
		return nil, err
	}
	return nil, nil
}

// An explicit Go -o file name is preserved on every platform, including Windows.
func sharedCompileOutputPath(directory, requested string) string {
	if filepath.IsAbs(requested) {
		return requested
	}
	return filepath.Join(directory, requested)
}

func compilerEnvironmentKey(environment []string) []string {
	values := map[string]string{}
	for _, entry := range environment {
		offset := 0
		if strings.HasPrefix(entry, "=") {
			offset = 1
		}
		at := strings.IndexByte(entry[offset:], '=')
		if at < 0 {
			values[entry] = ""
			continue
		}
		at += offset
		key := entry[:at]
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		values[key] = entry[at+1:]
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result
}

func overlayNames(overlay map[string][]byte) []string {
	names := make([]string, 0, len(overlay))
	for name := range overlay {
		names = append(names, name)
	}
	return names
}
