package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/modfile"
	"wefthq.dev/weft/internal/testutil/gotestenv"
)

type developmentBuildFixture struct {
	base, main, nested, sibling, first, second string
	toolchain                                  string
	env                                        []string
}

// pinnedGoStderrLimit bounds the go command's stderr carried in a failure.
const pinnedGoStderrLimit = 2048

// pinnedGoUnavailableError is the typed precondition for a pin the host cannot
// resolve, for example an offline gate whose module cache lacks the toolchain.
type pinnedGoUnavailableError struct {
	Toolchain, GOPROXY, GOMODCACHE, Stderr string
	Err                                    error
}

func (e *pinnedGoUnavailableError) Error() string {
	return fmt.Sprintf("pinned Go toolchain %s unavailable (GOPROXY=%q GOMODCACHE=%q; seed it into the module cache, see CONTRIBUTING.md \"Local toolchain and linter recipe\"): %v: %s",
		e.Toolchain, e.GOPROXY, e.GOMODCACHE, e.Err, e.Stderr)
}

func (e *pinnedGoUnavailableError) Unwrap() error { return e.Err }

func boundedStderr(raw []byte) string {
	text := strings.TrimSpace(string(raw))
	if len(text) <= pinnedGoStderrLimit {
		return text
	}
	return text[:pinnedGoStderrLimit] + fmt.Sprintf(" ...[truncated %d bytes]", len(text)-pinnedGoStderrLimit)
}

// developmentBuildToolchain returns the go and toolchain directives of the
// repository workspace, the single source of the pin (see go-toolchain-pin.sh).
func developmentBuildToolchain(t *testing.T) (goVersion, toolchain string) {
	t.Helper()
	raw, err := os.ReadFile("../../go.work")
	if err != nil {
		t.Fatal(err)
	}
	work, err := modfile.ParseWork("go.work", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	if work.Go == nil || work.Toolchain == nil {
		t.Fatal("go.work declares no go or toolchain directive")
	}
	return work.Go.Version, work.Toolchain.Name
}

// resolvePinnedGo selects toolchain in the inherited environment and returns
// its GOROOT and module cache, or a typed error carrying the go stderr.
func resolvePinnedGo(t *testing.T, toolchain string) (goroot, modcache string, err error) {
	t.Helper()
	cmd := exec.Command("go", "env", "GOROOT", "GOMODCACHE")
	cmd.Env = gotestenv.NoTelemetry(t, append(os.Environ(), "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN="+toolchain), "")
	out, runErr := cmd.Output()
	if runErr != nil {
		var exit *exec.ExitError
		stderr := ""
		if errors.As(runErr, &exit) {
			stderr = boundedStderr(exit.Stderr)
		}
		return "", "", &pinnedGoUnavailableError{Toolchain: toolchain, GOPROXY: os.Getenv("GOPROXY"), GOMODCACHE: os.Getenv("GOMODCACHE"), Stderr: stderr, Err: runErr}
	}
	paths := strings.Fields(string(out))
	if len(paths) != 2 {
		return "", "", fmt.Errorf("unexpected Go environment for %s: %s", toolchain, out)
	}
	return paths[0], paths[1], nil
}

func (f *developmentBuildFixture) run(t *testing.T, root string, extra []string, program string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Dir, cmd.Env = root, append(append([]string{}, f.env...), extra...)
	out, err := cmd.CombinedOutput()
	t.Logf("cwd=%s %s %v: %s", root, program, args, out)
	if err != nil {
		t.Fatalf("required fixture command failed: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *developmentBuildFixture) probe(t *testing.T, root string) string {
	t.Helper()
	out := f.run(t, root, nil, filepath.Join(root, "weft"))
	// Refused calls log to stderr before the probe's single JSON stdout line.
	if index := strings.LastIndex(out, "\n{"); index >= 0 {
		return out[index+1:]
	}
	return out
}

func (*developmentBuildFixture) read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (*developmentBuildFixture) write(t *testing.T, root, path, body string) {
	t.Helper()
	path = filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil { // #nosec G703 -- paths come from test-owned TempDir roots and fixture literals, never external input.
		t.Fatal(err)
	}
}

func newDevelopmentBuildFixture(t *testing.T) *developmentBuildFixture {
	t.Helper()
	f := &developmentBuildFixture{base: t.TempDir()}
	goVersion, toolchain := developmentBuildToolchain(t)
	f.toolchain = toolchain
	// Resolve the repository pin before changing HOME/GOPATH. Failure is fatal.
	goroot, modcache, err := resolvePinnedGo(t, toolchain)
	if err != nil {
		t.Fatalf("required pinned Go: %v", err)
	}
	pin := filepath.Join(goroot, "bin")
	controlledPath := pin
	for _, name := range []string{"git", "make", "sh", "env", "sed", "mkdir"} {
		tool, err := exec.LookPath(name)
		if err != nil {
			t.Fatalf("required tool %s: %v", name, err)
		}
		controlledPath += string(os.PathListSeparator) + filepath.Dir(tool)
	}
	for _, key := range []string{"home", "cache", "gopath"} {
		if err := os.Mkdir(filepath.Join(f.base, key), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range os.Environ() {
		key, _, _ := strings.Cut(value, "=")
		if strings.HasPrefix(key, "GIT_") || strings.HasPrefix(key, "GO") || key == "HOME" || key == "PATH" || key == "MAKEFLAGS" || key == "MFLAGS" || key == EnvDisableStalenessCheck {
			continue
		}
		f.env = append(f.env, value)
	}
	f.env = append(f.env, "PATH="+controlledPath, "HOME="+filepath.Join(f.base, "home"), "GOENV=off", "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN="+toolchain, "GOCACHE="+filepath.Join(f.base, "cache"), "GOPATH="+filepath.Join(f.base, "gopath"), "GOMODCACHE="+modcache, EnvDisableStalenessCheck+"=", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_COMMITTER_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	f.env = gotestenv.NoTelemetry(t, f.env, filepath.Join(f.base, "home"))
	if version := f.run(t, f.base, nil, filepath.Join(pin, "go"), "version"); !strings.HasPrefix(version, "go version "+toolchain+" ") {
		t.Fatalf("wrong selected Go: %s", version)
	}
	entries, err := os.ReadDir(filepath.Join(f.base, "cache"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("build cache must initially be private and empty: %v %v", entries, err)
	}
	f.main = filepath.Join(f.base, "main")
	f.nested, f.sibling = filepath.Join(f.main, "nested"), filepath.Join(f.base, "sibling")
	if err := os.Mkdir(f.main, 0700); err != nil {
		t.Fatal(err)
	}
	makefile := f.read(t, "../../Makefile")
	_, stageTail, ok := strings.Cut(makefile, "stage-bundled-binary:\n")
	if !ok {
		t.Fatal("production staging recipe missing")
	}
	stage, _, _ := strings.Cut(stageTail, "\n\nbuild: stage-bundled-binary")
	recipe := "BUNDLED_PLUGIN_BINARY := internal/plugin/bundled/staged/weft-local/bin/weft-local\n.PHONY: build stage-bundled-binary\nstage-bundled-binary:\n" + stage + "\n\nbuild: stage-bundled-binary\n" + developmentRecipe(t) + "\n"
	provenance := f.read(t, "stale_binary_provenance.go")
	recipe, provenance = developmentFixtureMutation(t, recipe, provenance)
	f.write(t, f.main, "Makefile", recipe)
	f.write(t, f.main, "internal/mcp/stale_binary_provenance.go", provenance)
	for _, path := range []string{
		"stale_binary.go", "daemon_freshness.go", "stale_binary_linked.go",
		"stale_binary_linked_unix.go", "stale_binary_linked_other.go",
	} {
		f.write(t, f.main, "internal/mcp/"+path, f.read(t, path))
	}
	entries, err = os.ReadDir("../freshness")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".go") && !strings.HasSuffix(entry.Name(), "_test.go") {
			f.write(t, f.main, "internal/freshness/"+entry.Name(), f.read(t, "../freshness/"+entry.Name()))
		}
	}
	// Before the fix the original recipe does not use this helper. This permits
	// the same regression to expose wrong real metadata, rather than a missing file.
	helper, err := os.ReadFile("../scripts/development-go-build")
	if err == nil {
		f.write(t, f.main, "internal/scripts/development-go-build", string(helper))
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	f.write(t, f.main, "go.mod", `module wefthq.dev/weft

go `+goVersion+`

toolchain `+toolchain+`

require github.com/mark3labs/mcp-go v0.28.0
require (
 github.com/spf13/cast v1.7.1 // indirect
 github.com/yosida95/uritemplate/v3 v3.0.2 // indirect
)
`)
	f.write(t, f.main, "go.sum", f.read(t, "../../go.sum"))
	f.write(t, f.main, "internal/cli/version.go", "package cli\nvar Version string\n")
	f.write(t, f.main, "cmd/weft-local/main.go", "package main\nvar Version string\nfunc main() {}\n")
	f.write(t, f.main, "cmd/weft/main.go", `package main
import ("wefthq.dev/weft/internal/mcp"; _ "wefthq.dev/weft/internal/cli")
func main() { mcp.Probe() }
`)
	f.write(t, f.main, "internal/mcp/probe.go", developmentProbeSource)
	f.write(t, f.main, ".gitignore", "/nested/\n/weft\n/weft-local\n/internal/plugin/bundled/staged/\n")
	f.run(t, f.main, nil, "git", "init", "-q")
	f.run(t, f.main, nil, "git", "add", ".")
	f.run(t, f.main, nil, "git", "-c", "core.hooksPath=/dev/null", "commit", "-qm", "first")
	f.first = f.run(t, f.main, nil, "git", "rev-parse", "HEAD")
	f.write(t, f.main, "marker", "second\n")
	f.run(t, f.main, nil, "git", "add", "marker")
	f.run(t, f.main, nil, "git", "-c", "core.hooksPath=/dev/null", "commit", "-qm", "second")
	f.second = f.run(t, f.main, nil, "git", "rev-parse", "HEAD")
	if f.first == f.second {
		t.Fatal("fixture HEADs must differ")
	}
	for _, root := range []string{f.nested, f.sibling} {
		f.run(t, f.main, nil, "git", "worktree", "add", "--detach", root, f.first)
		marker, err := os.Stat(filepath.Join(root, ".git"))
		if err != nil || !marker.Mode().IsRegular() {
			t.Fatalf("not a real linked worktree: %v %v", marker, err)
		}
		if head := f.run(t, root, nil, "git", "rev-parse", "HEAD"); head != f.first || head == f.second {
			t.Fatalf("linked HEAD not divergent: %s", head)
		}
	}
	return f
}

const developmentProbeSource = `package mcp
import ("context"; "encoding/json"; "os"; gomcp "github.com/mark3labs/mcp-go/mcp")
type Tool interface { Definition() gomcp.Tool }
type fixtureTool struct{}
func (fixtureTool) Definition() gomcp.Tool { return gomcp.NewTool("fixture") }
func Probe() {
 w:=newStaleBinaryWatcher()
 called:=false
 handler:=wrapToolHandlerWithStaleBinaryHardFail(fixtureTool{},func(context.Context,gomcp.CallToolRequest)(*gomcp.CallToolResult,error){called=true; return gomcp.NewToolResultText("fixture reached"),nil},w)
 result,err:=handler(context.Background(),gomcp.CallToolRequest{})
 if err!=nil {panic(err)}
 s:=w.status()
 _=json.NewEncoder(os.Stdout).Encode(map[string]any{"freshness":s.freshness,"reason":s.reason,"build_revision":s.buildRevision,"source_revision":s.sourceRevision,"build_modified":s.buildModified,"handler_called":called,"result":result})
}
`
