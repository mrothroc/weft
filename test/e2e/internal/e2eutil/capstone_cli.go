package e2eutil

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/runtimeenv"

	"wefthq.dev/weft/core/timefmt"
)

// Capstone CLI helpers shared by the capstone packages: an isolated CLI
// fixture, subprocess execution and JSON envelope assertions.

// CapstoneHost carries the ONE resolved binary and the repo root.
type CapstoneHost struct {
	Binary string
	Repo   string
}

// ResolveCapstoneBinary returns the single binary every subprocess arm must use.
//
// WEFT_CAPSTONE_BINARY is the positive-control switch: the operator builds the
// pre-release merge-base and points the capstone at it. When unset we use the
// package-level binaryPath that TestMain built from this tree.
//
// ⛔ The override swaps the BINARY, never the TEST SOURCE. The control run also
// copies aj_capstone*.go into a merge-base worktree so source-reading arms read
// merge-base files — see the compilation constraint at the top of this file.
func ResolveCapstoneBinary(t *testing.T) CapstoneHost {
	t.Helper()
	repo := FindRepoRoot()
	binary := selectedBinary()
	if binary == "" {
		t.Fatal("instrument failure: no capstone binary (WEFT_CAPSTONE_BINARY unset and TestMain built none)")
	}
	abs, err := filepath.Abs(binary)
	if err != nil {
		t.Fatalf("instrument failure: resolving binary path: %v", err)
	}
	// #nosec G703 -- the path is the operator-selected capstone binary
	// (WEFT_CAPSTONE_BINARY) or the TestMain-built one, not request input.
	if _, err := os.Stat(abs); err != nil {
		t.Fatalf("instrument failure: binary %q: %v", abs, err)
	}
	return CapstoneHost{Binary: abs, Repo: repo}
}

var localIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

type CLIFixture struct {
	Binary, Root, DB string
	Env              []string
}

func NewCLIFixture(t *testing.T, binary string) CLIFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// BA initializes root as a checkout; managed workers must live outside it.
	runtime, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(runtime, 0700); err != nil {
		t.Fatal(err)
	}
	f := CLIFixture{Binary: binary, Root: root, DB: filepath.Join(root, ".weft", "sdlc.db")}
	// Also clear inherited keys when passed to startMCPWithBinary's merging helper.
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		f.Env = append(f.Env, key+"=")
	}
	vars := map[string]string{"HOME": root, "USERPROFILE": root, "WEFT_RUNTIME_DIR": runtime, "WEFT_HOME": filepath.Join(root, ".weft"), "PATH": os.Getenv("PATH"), "WEFT_DB": f.DB, "WEFT_NO_KEYCHAIN": "1", "WEFT_MCP_DISABLE_STALENESS_CHECK": "1", "GOTOOLCHAIN": "auto", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull}
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "WEFT_BUNDLED_PLUGIN_CACHE", "TMPDIR"} {
		vars[key] = filepath.Join(root, "private", key)
		if err := os.MkdirAll(vars[key], 0700); err != nil {
			t.Fatal(err)
		}
	}
	for key, value := range vars {
		f.Env = SetEnv(f.Env, key, value)
	}
	f.Env = runtimeenv.WorkerEnv(f.Env)
	// init is host-owned and uses cwd, before any provider/store command runs.
	f.Run(t, "init")
	if _, err := os.Stat(filepath.Join(root, ".weft", "config.json")); err != nil {
		t.Fatalf("isolation: binary did not initialize own .weft: %v", err)
	}
	return f
}

func (f CLIFixture) Run(t *testing.T, args ...string) CommandResult {
	t.Helper()
	args = append([]string{"--db", f.DB}, args...)
	r, err := runExecCommand(f.Root, f.Env, 20*time.Second, f.Binary, args...)
	RequireCommandSuccess(t, append([]string{f.Binary}, args...), r.Out, r.Err, err)
	return r
}

func (f CLIFixture) Object(t *testing.T, args ...string) map[string]any {
	t.Helper()
	return DecodeObject(t, f.Run(t, args...).Out)
}

func (f CLIFixture) Project(t *testing.T) string {
	t.Helper()
	return LocalID(t, f.Object(t, "projects", "create", "--name", "AU fixture"))
}

func (f CLIFixture) Task(t *testing.T, p, title string) string {
	t.Helper()
	return LocalID(t, f.Object(t, "tasks", "create", "--project-id", p, "--name", title, "--description", "LOCAL_WORKER_SUCCESS"))
}

func LocalID(t *testing.T, m map[string]any) string {
	t.Helper()
	id := StringField(t, m, "id")
	if !localIDPattern.MatchString(id) {
		t.Fatalf("provider isolation: expected weft-local hex ID, got %q", id)
	}
	return id
}

func RowsField(t *testing.T, m map[string]any, key string) []any {
	t.Helper()
	rows, ok := m[key].([]any)
	if !ok {
		t.Fatalf("envelope boundary: missing/non-array %s: actual type=%T; keys=%v", key, m[key], SortedKeys(m))
	}
	return rows
}

func MapField(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	v, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("envelope boundary: missing/non-object %s: actual type=%T; keys=%v", key, m[key], SortedKeys(m))
	}
	return v
}

// Diagnostics describe envelope shape without printing potentially large payloads.
func SortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func excerpt(text string) string {
	const limit = 512
	if len(text) > limit {
		return text[:limit] + " [truncated]"
	}
	return text
}

func ScalarText(value any) string {
	switch v := value.(type) {
	case string:
		return fmt.Sprintf("%q", excerpt(v))
	case nil, bool, float64, int:
		return fmt.Sprint(v)
	default:
		return fmt.Sprintf("<%T>", v)
	}
}

func AssertFields(t *testing.T, m map[string]any, want map[string]any) {
	t.Helper()
	for _, key := range SortedKeys(want) {
		value := want[key]
		if n, ok := value.(int); ok {
			value = float64(n)
		}
		if !reflect.DeepEqual(m[key], value) {
			t.Errorf("field %s=%s (type %T), want %s; keys=%v", key, ScalarText(m[key]), m[key], ScalarText(value), SortedKeys(m))
		}
	}
}

type IsolatedEnv struct {
	Root, Home string
	Env        []string
}

func NewIsolatedEnv(t *testing.T) IsolatedEnv {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := IsolatedEnv{Root: filepath.Join(base, "project"), Home: filepath.Join(base, "home")}
	vars := map[string]string{"PATH": os.Getenv("PATH"), "GOTOOLCHAIN": "auto", "HOME": f.Home,
		"WEFT_NO_KEYCHAIN": "1", "WEFT_MCP_DISABLE_STALENESS_CHECK": "", "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.DevNull,
		"GIT_AUTHOR_NAME": "AH fixture", "GIT_AUTHOR_EMAIL": "ah@example.invalid", "GIT_COMMITTER_NAME": "AH fixture", "GIT_COMMITTER_EMAIL": "ah@example.invalid"}
	if budget, ok := os.LookupEnv("GOMAXPROCS"); ok {
		vars["GOMAXPROCS"] = budget
	}
	for key, leaf := range map[string]string{"TMPDIR": "tmp", "WEFT_BUNDLED_PLUGIN_CACHE": "bundled", "XDG_CONFIG_HOME": "config", "XDG_CACHE_HOME": "cache", "XDG_DATA_HOME": "data", "XDG_STATE_HOME": "state", "XDG_RUNTIME_DIR": "runtime", "GOBIN": "bin"} {
		vars[key] = filepath.Join(base, leaf)
		if err := os.MkdirAll(vars[key], 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{f.Root, f.Home, filepath.Join(f.Root, ".weft/plugins"), filepath.Join(f.Home, ".weft/plugins")} {
		if err := os.MkdirAll(p, 0700); err != nil {
			t.Fatal(err)
		}
	}
	MarkProjectInitialized(t, f.Root)
	vars["WEFT_DB"] = filepath.Join(f.Root, ".weft/sdlc.db")
	for k, v := range vars {
		f.Env = append(f.Env, k+"="+v)
	}
	f.Env = runtimeenv.WorkerEnv(f.Env)
	return f
}

func ReadTestFile(t *testing.T, path string) string {
	t.Helper()
	b, e := os.ReadFile(path) // #nosec G703 -- fixture-owned file or explicitly selected read-only binary/source artifact.
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}

func HashString(body string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(body))) }

type CommandResult struct {
	Out, Err string
	Code     int
}

func ExecCommand(t *testing.T, dir string, env []string, timeout time.Duration, name string, args ...string) CommandResult {
	t.Helper()
	r, err := runExecCommand(dir, env, timeout, name, args...)
	var exitErr *exec.ExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		t.Fatalf("instrument timeout: %s %v: %v\n%s", name, args, err, r.Err)
	case errors.As(err, &exitErr):
		r.Code = exitErr.ExitCode()
	case err != nil:
		t.Fatalf("instrument start: %v", err)
	}
	return r
}

func runExecCommand(dir string, env []string, timeout time.Duration, name string, args ...string) (CommandResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) // #nosec G702 -- test-owned fixtures and selected harness binary.
	cmd.Dir = dir
	cmd.Env = env
	cmd.WaitDelay = 2 * time.Second
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	err := cmd.Run()
	r := CommandResult{Out: out.String(), Err: stderr.String()}
	if ctx.Err() != nil {
		err = errors.Join(ctx.Err(), err)
	}
	return r, err
}

func (r CommandResult) Expect(t *testing.T, code int) {
	t.Helper()
	if r.Code != code {
		t.Fatalf("exit=%d want=%d\nstdout=%s\nstderr=%s", r.Code, code, r.Out, r.Err)
	}
}

func (f IsolatedEnv) CLI(t *testing.T, binary string, code int, args ...string) CommandResult {
	t.Helper()
	r := ExecCommand(t, f.Root, f.Env, 20*time.Second, binary, args...)
	r.Expect(t, code)
	return r
}

func DecodeObject(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("expected JSON object: %v\n%s", err, body)
	}
	return m
}

func SetEnv(env []string, key, value string) []string {
	out := make([]string, 0, len(env)+1)
	for _, s := range env {
		if !strings.HasPrefix(s, key+"=") {
			out = append(out, s)
		}
	}
	return append(out, key+"="+value)
}

func AttributeBinary(t *testing.T, binary string) {
	t.Helper()
	r := ExecCommand(t, FindRepoRoot(), os.Environ(), 15*time.Second, "go", "version", "-m", binary)
	r.Expect(t, 0)
	info, e := os.Stat(binary) // #nosec G703 -- read-only attribution of the explicitly selected test binary.
	if e != nil {
		t.Fatal(e)
	}
	t.Logf("binary=%s sha256=%s mtime=%s\n%s", binary, HashString(ReadTestFile(t, binary)), timefmt.Format(info.ModTime()), r.Out)
}

func DecodeJSON(t *testing.T, raw string, target any) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), target); err != nil {
		t.Fatalf("JSON boundary: %v raw=%s", err, raw)
	}
}

// FindingRows returns the findings rows, failing when the field is absent or
// not an array.
func FindingRows(t *testing.T, m map[string]any) []map[string]any {
	t.Helper()
	raw := RowsField(t, m, "findings")
	findings := make([]map[string]any, 0, len(raw))
	for _, row := range raw {
		finding, ok := row.(map[string]any)
		if !ok {
			t.Fatalf("finding row is not an object: %T", row)
		}
		findings = append(findings, finding)
	}
	return findings
}
