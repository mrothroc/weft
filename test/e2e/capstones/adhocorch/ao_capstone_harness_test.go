//go:build darwin || linux

package adhocorch

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// aoFixture is one isolated ad hoc orchestration scenario: a git project (the
// run's source root), a private HOME/runtime/cache, a private bin directory
// holding the two stub engines, and a witness directory they write to.
//
// Every host invocation runs the RESOLVED capstone binary (WEFT_CAPSTONE_BINARY
// when set) so a positive control over an earlier build cannot silently pass on
// the fixed binary.
type aoFixture struct {
	root     string // project checkout: the ad hoc run's source root
	home     string // isolated HOME for the run
	runtime  string // WEFT_RUNTIME_DIR (0700), holds the provisioned workspace
	bin      string // private PATH prefix holding the stub engines
	witness  string // engine observation directory
	cache    string // WEFT_BUNDLED_PLUGIN_CACHE
	remote   string // bare origin, so "nothing was pushed" is observable
	db       string // <root>/.weft/sdlc.db
	daemonDB string // <root>/.weft/daemon.db
	env      []string
	binary   string
	project  string
	task     string
}

// aoInheritedEnv lists the ambient keys the fixture keeps. The Go toolchain
// caches make the bundled verification gate affordable, and PATH locates the
// shell and git. Every other ambient key starts empty.
var aoInheritedEnv = []string{"PATH", "GOCACHE", "GOMODCACHE", "GOPATH", "GOROOT", "GOFLAGS", "GOPROXY", "GOSUMDB", "GOPRIVATE", "GONOSUMDB", "GOTOOLCHAIN"}

// aoGoCache resolves the Go build cache this machine already uses. The fixture
// home is a throwaway directory, so leaving GOCACHE to default resolution would
// point the bundled verification gate at an empty cache and charge the capstone a
// cold standard-library compile. A missing toolchain is a fixture precondition
// failure, never a silently-skipped build.
func aoGoCache(t *testing.T) string {
	t.Helper()
	binary, err := exec.LookPath("go")
	if err != nil {
		t.Fatalf("instrument failure: the verification gate needs the go toolchain on PATH: %v", err)
	}
	out, err := exec.Command(binary, "env", "GOCACHE").Output() // #nosec G204 -- read-only toolchain query.
	if err != nil {
		t.Fatalf("instrument failure: go env GOCACHE: %v", err)
	}
	cache := strings.TrimSpace(string(out))
	if cache == "" {
		t.Fatal("instrument failure: go env GOCACHE reported no build cache")
	}
	return cache
}

// aoOptions selects the fixture's workflow and stage timing.
type aoOptions struct {
	daemon      func(aoFixture) string
	process     string        // .weft/process.yaml body; empty means aoProcessYAML
	stock       bool          // ship no tier-1 workflow, so the project's process_name selects the bundled definition
	processName string        // the project's configured process (projects update --process-name)
	stageDelay  time.Duration // design-stage sleep, so a lease renewal is observable
	title       string
	acceptance  string
}

func aoEnv(vars map[string]string) []string {
	values := map[string]string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	// Clear inherited ambient state first: one authoritative environment is the
	// only way a credential or an operator pointer cannot reach the run.
	for key := range values {
		values[key] = ""
	}
	for _, key := range aoInheritedEnv {
		if value, ok := os.LookupEnv(key); ok {
			values[key] = value
		}
	}
	for key, value := range vars {
		values[key] = value
	}
	out := make([]string, 0, len(values))
	for key, value := range values {
		out = append(out, key+"="+value)
	}
	sort.Strings(out)
	return out
}

// aoResolveBinary resolves the capstone binary: the operator-selected
// WEFT_CAPSTONE_BINARY when set, otherwise the host TestMain built.
func aoResolveBinary(t *testing.T) string {
	t.Helper()
	abs := e2eutil.ResolveCapstoneBinary(t).Binary
	info, err := os.Stat(abs) // #nosec G703 -- the operator-selected capstone binary, not request input.
	if err != nil {
		t.Fatalf("instrument failure: binary %q: %v", abs, err)
	}
	if info.IsDir() || info.Mode()&0111 == 0 {
		t.Fatalf("instrument failure: binary %q is not executable", abs)
	}
	return abs
}

// aoAttribute records which build produced this run's results, from the
// binary's own stamps rather than the checkout.
func aoAttribute(t *testing.T, binary string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	version := exec.CommandContext(ctx, binary, "--version") // #nosec G204 -- explicitly selected test binary.
	version.Env = aoEnv(map[string]string{"HOME": t.TempDir()})
	stamps := exec.CommandContext(ctx, "go", "version", "-m", binary) // #nosec G204 -- read-only attribution.
	out, err := version.CombinedOutput()
	if err != nil {
		t.Fatalf("instrument failure: %s --version: %v\n%s", binary, err, out)
	}
	modules, moduleErr := stamps.CombinedOutput()
	if moduleErr != nil {
		modules = []byte(fmt.Sprintf("go version -m unavailable: %v", moduleErr))
	}
	t.Logf("ao-binary=%s\nversion:\n%s\nbuild-info:\n%s", binary, bytes.TrimSpace(out), bytes.TrimSpace(modules))
}

func aoWrite(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func newAOFixture(t *testing.T, o aoOptions) aoFixture {
	t.Helper()
	if o.process == "" && !o.stock {
		o.process = aoProcessYAML
	}
	if o.title == "" {
		o.title = "ao ad hoc orchestration fixture"
	}
	if o.acceptance == "" {
		// Path-free on purpose: the happy-path arms assert that a path-free
		// acceptance check lets its edge continue without evaluated credit, and the
		// non-design arm exercises the same path-free contract.
		// Naming any file here, root-level included, makes the check compare it.
		o.acceptance = "The ad hoc orchestration result is recorded and committed"
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := aoFixture{
		root:    filepath.Join(base, "project"),
		home:    filepath.Join(base, "home"),
		runtime: filepath.Join(base, "runtime"),
		bin:     filepath.Join(base, "bin"),
		witness: filepath.Join(base, "witness"),
		cache:   filepath.Join(base, "cache"),
		remote:  filepath.Join(base, "remote.git"),
	}
	f.db = filepath.Join(f.root, ".weft", "sdlc.db")
	f.daemonDB = filepath.Join(f.root, ".weft", "daemon.db")
	for _, dir := range []string{f.root, f.home, f.runtime, f.bin, f.witness, f.cache} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{f.home, f.runtime} {
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}

	daemon := aoDaemonYAML
	if o.daemon != nil {
		daemon = o.daemon(f)
	}
	aoSeedProject(t, f.root, o.process, daemon)
	// A configured remote makes "nothing was pushed" observable: the run must
	// leave both refs/remotes and the remote's own ref list empty.
	if result := aoGit(t, f.root, "init", "--bare", "-q", f.remote); result.code != 0 {
		t.Fatalf("fixture bare remote: %s", result)
	}
	if result := aoGit(t, f.root, "remote", "add", "origin", f.remote); result.code != 0 {
		t.Fatalf("fixture origin: %s", result)
	}
	f.binary = aoResolveBinary(t)
	aoInstallEngines(t, f.bin)

	f.env = aoEnv(map[string]string{
		"HOME":                             f.home,
		"WEFT_HOME":                        filepath.Join(f.home, ".weft"),
		"WEFT_DB":                          f.db,
		"WEFT_RUNTIME_DIR":                 f.runtime,
		"WEFT_BUNDLED_PLUGIN_CACHE":        f.cache,
		"WEFT_NO_KEYCHAIN":                 "1",
		"WEFT_MCP_DISABLE_STALENESS_CHECK": "1",
		"WEFT_LOG_LEVEL":                   "ERROR",
		// No network: a credential or cloud read is an observable failure.
		"WEFT_API_URL":        "http://127.0.0.1:1",
		"WEFT_WORKER_API_URL": "http://127.0.0.1:1",
		"TMPDIR":              filepath.Join(base, "tmp"),
		"XDG_CONFIG_HOME":     filepath.Join(base, "xdg-config"),
		"XDG_CACHE_HOME":      filepath.Join(base, "xdg-cache"),
		"XDG_DATA_HOME":       filepath.Join(base, "xdg-data"),
		"XDG_STATE_HOME":      filepath.Join(base, "xdg-state"),
		"GOTOOLCHAIN":         "auto",
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_COUNT":    "0",
		"GIT_TERMINAL_PROMPT": "0",
		"GOCACHE":             aoGoCache(t),
		"PATH":                f.bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"AO_WITNESS":          f.witness,
	})
	for _, key := range []string{"TMPDIR", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		path := aoEnvValue(t, f.env, key)
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if o.stageDelay > 0 {
		f.env = append(f.env, fmt.Sprintf("AO_STAGE_DELAY=%d", int(o.stageDelay/time.Second)))
	}
	// The fixture stubs must be what a dispatch finds first on its own PATH.
	f.assertEnginesResolve(t)

	// init is host-owned and uses cwd, before any provider or store command.
	// No `weft init`: the fixture tree is already a project (committed .weft
	// process and daemon config), and init would only re-extract a workflow.
	f.project = e2eutil.StringField(t, f.object(t, "projects", "create", "--name", "ao ad hoc orchestration"), "id")
	if _, err := os.Stat(f.db); err != nil {
		t.Fatalf("isolation: the binary did not create the fixture store %s: %v", f.db, err)
	}
	// A configured process is the project-level selection of a bundled
	// definition: with no tier-1 file, the run resolves this name instead.
	if o.processName != "" {
		f.run(t, "projects", "update", "--project-id", f.project, "--process-name", o.processName)
	}
	f.task = e2eutil.StringField(t, f.object(t,
		"tasks", "create",
		"--project-id", f.project,
		"--name", o.title,
		"--description", "Design and implement the fixture result for the ad hoc orchestration capstone.",
		"--acceptance-criteria", o.acceptance,
	), "id")
	return f
}

// assertEnginesResolve proves the fixture stubs are the binaries a dispatch
// will find on the fixture PATH, so an installed codex/pi cannot be used.
func (f aoFixture) assertEnginesResolve(t *testing.T) {
	t.Helper()
	pathValue := aoEnvValue(t, f.env, "PATH")
	for _, name := range []string{"codex", "pi"} {
		want := filepath.Join(f.bin, name)
		if _, err := os.Stat(want); err != nil {
			t.Fatalf("fixture engine %s missing: %v", name, err)
		}
		shadowed := ""
		for _, dir := range strings.Split(pathValue, string(os.PathListSeparator)) {
			if dir == "" {
				continue
			}
			candidate := filepath.Join(dir, name)
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() || info.Mode()&0100 == 0 {
				continue
			}
			shadowed = candidate
			break
		}
		if shadowed != want {
			t.Fatalf("fixture engine %s resolves to %q, want %q", name, shadowed, want)
		}
	}
}

func aoEnvValue(t *testing.T, env []string, key string) string {
	t.Helper()
	for _, entry := range env {
		if name, value, ok := strings.Cut(entry, "="); ok && name == key {
			return value
		}
	}
	t.Fatalf("fixture env has no %s", key)
	return ""
}

// aoResult is one observed host invocation.
type aoResult struct {
	args   []string
	out    string
	stderr string
	code   int
}

func (r aoResult) String() string {
	return fmt.Sprintf("%v exit=%d\nstdout:\n%s\nstderr:\n%s", r.args, r.code, aoExcerpt(r.out), aoExcerpt(r.stderr))
}

// exec runs the resolved capstone binary in the project root with the fixture
// environment. It never consults the test process's own environment.
func (f aoFixture) exec(t *testing.T, timeout time.Duration, dir string, args ...string) aoResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, f.binary, args...) // #nosec G204 -- the explicitly selected capstone binary.
	cmd.Dir = dir
	cmd.Env = f.env
	cmd.WaitDelay = 2 * time.Second
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		t.Fatalf("instrument timeout: %v: %v\nstdout:\n%s\nstderr:\n%s", args, ctx.Err(), aoExcerpt(out.String()), aoExcerpt(stderr.String()))
	}
	result := aoResult{args: args, out: out.String(), stderr: stderr.String()}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("instrument start %v: %v", args, err)
		}
		result.code = exit.ExitCode()
	}
	return result
}

// run is exec with the boundary assertion that the command succeeded.
func (f aoFixture) run(t *testing.T, args ...string) string {
	t.Helper()
	result := f.exec(t, 60*time.Second, f.root, args...)
	if result.code != 0 {
		t.Fatalf("CLI boundary %v: want exit 0: %s", args, result)
	}
	return result.out
}

func (f aoFixture) object(t *testing.T, args ...string) map[string]any {
	t.Helper()
	return aoDecode(t, f.run(t, args...))
}

// dispatchArgs is the ad hoc dispatch under test. The baseline engine is codex;
// each stage's own declaration selects the engine and model actually used.
func (f aoFixture) dispatchArgs(extra ...string) []string {
	args := []string{"tasks", "dispatch", f.task, "--placement", "adhoc", "--executor", "codex", "--root", f.root}
	return append(args, extra...)
}

func (f aoFixture) dispatch(t *testing.T, extra ...string) aoResult {
	t.Helper()
	return f.exec(t, 120*time.Second, f.root, f.dispatchArgs(extra...)...)
}

// aoPending is a started host invocation whose completion the caller reads.
//
// done is closed once the process has exited, so a long-running observer can stop
// with the run instead of outliving it.
type aoPending struct {
	cmd    *exec.Cmd
	out    bytes.Buffer
	stderr bytes.Buffer
	wait   chan error
	done   chan struct{}
	args   []string
}

func (f aoFixture) start(t *testing.T, timeout time.Duration, args ...string) *aoPending {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, f.binary, args...) // #nosec G204 -- the explicitly selected capstone binary.
	cmd.Dir = f.root
	cmd.Env = f.env
	cmd.WaitDelay = 2 * time.Second
	p := &aoPending{cmd: cmd, wait: make(chan error, 1), done: make(chan struct{}), args: args}
	cmd.Stdout, cmd.Stderr = &p.out, &p.stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("instrument start %v: %v", args, err)
	}
	go func() {
		err := cmd.Wait()
		p.wait <- err
		close(p.done)
	}()
	return p
}

func (p *aoPending) result(t *testing.T) aoResult {
	t.Helper()
	err := <-p.wait
	result := aoResult{args: p.args, out: p.out.String(), stderr: p.stderr.String()}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("instrument wait %v: %v", p.args, err)
		}
		result.code = exit.ExitCode()
	}
	return result
}

func (f aoFixture) taskStatus(t *testing.T) string {
	t.Helper()
	status, ok := f.object(t, "tasks", "get", "--task-id", f.task)["status"].(string)
	if !ok || status == "" {
		t.Fatalf("task get returned no status")
	}
	return status
}

// aoGit runs git against the fixture with a deterministic configuration.
func aoGit(t *testing.T, dir string, args ...string) aoResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...) // #nosec G204 -- fixture-owned repository.
	// Reading the ambient HOME is safe here: git config reads are redirected to
	// /dev/null and no fixture path is derived from it.
	cmd.Env = aoEnv(map[string]string{
		"GIT_CONFIG_GLOBAL":   os.DevNull,
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_CONFIG_COUNT":    "0",
		"GIT_TERMINAL_PROMPT": "0",
		"HOME":                os.Getenv("HOME"),
	})
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	err := cmd.Run()
	result := aoResult{args: append([]string{dir}, args...), out: strings.TrimSpace(out.String()), stderr: stderr.String()}
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("instrument git start: %v", err)
		}
		result.code = exit.ExitCode()
	}
	return result
}

func aoGitOK(t *testing.T, dir string, args ...string) string {
	t.Helper()
	result := aoGit(t, dir, args...)
	if result.code != 0 {
		t.Fatalf("git boundary: %s", result)
	}
	return result.out
}

// --- host lease store -------------------------------------------------------

// aoGrant is one adhoc_grants row, read from the host lease store.
type aoGrant struct {
	LeaseToken          string
	State               string
	OwnerID             string
	SourceRoot          string
	TaskRef             sql.NullString
	GrantedAt           string
	ExpiresAt           string
	TerminalOperationID sql.NullString
}

// aoOperation is one adhoc_operations row.
type aoOperation struct {
	Kind  string
	State string
}

func aoOpenDB(t *testing.T, path string) (*sql.DB, bool) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false
		}
		t.Fatalf("stat %s: %v", path, err)
	}
	return e2eutil.OpenCapstoneDB(t, path), true
}

// aoGrantRows reads every grant from an already-open host lease store, so a
// caller that samples the store repeatedly can hold one handle instead of
// opening (and leaking) a fresh one per poll. It is the strict form: every
// failure is a test failure, which is what an assertion made after the run
// wants.
func aoGrantRows(t *testing.T, db *sql.DB) []aoGrant {
	t.Helper()
	grants, err := aoGrantRowsAttempt(db)
	if err != nil {
		t.Fatalf("read adhoc_grants: %v", err)
	}
	return grants
}

// aoGrantRowsAttempt is one read attempt that reports instead of failing, so a
// caller polling the live store can decide whether the failure is the store
// still being initialized.
func aoGrantRowsAttempt(db *sql.DB) ([]aoGrant, error) {
	rows, err := db.Query(`SELECT lease_token, state, owner_id, source_root, task_ref, granted_at, expires_at, terminal_operation_id FROM adhoc_grants ORDER BY granted_at, lease_token`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []aoGrant
	for rows.Next() {
		var g aoGrant
		if err := rows.Scan(&g.LeaseToken, &g.State, &g.OwnerID, &g.SourceRoot, &g.TaskRef, &g.GrantedAt, &g.ExpiresAt, &g.TerminalOperationID); err != nil {
			return out, err
		}
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	return out, nil
}

// aoGrantRowsWaitRetryable reports whether a read against daemon.db is worth
// retrying while a run is in flight, following the escalation-wait predicate in
// e2eutil: the HOST owns this store (internal/daemon/adhoclease) and creates it
// when the ad hoc run first acquires its grant, so the file can exist before the
// grants table does. Everything else is a real error.
func aoGrantRowsWaitRetryable(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "no such table: adhoc_grants") ||
		strings.Contains(msg, "unable to open database file")
}

func (f aoFixture) grants(t *testing.T) []aoGrant {
	t.Helper()
	db, ok := aoOpenDB(t, f.daemonDB)
	if !ok {
		return nil
	}
	defer func() { _ = db.Close() }()
	return aoGrantRows(t, db)
}

// operation reads the adhoc_operations row a released grant names as its
// terminal effect, so the assertion binds the grant to its own record.
func (f aoFixture) operation(t *testing.T, operationID string) aoOperation {
	t.Helper()
	db, ok := aoOpenDB(t, f.daemonDB)
	if !ok {
		t.Fatalf("host lease store %s does not exist", f.daemonDB)
	}
	defer func() { _ = db.Close() }()
	var op aoOperation
	if err := db.QueryRow(`SELECT kind, state FROM adhoc_operations WHERE operation_id=?`, operationID).Scan(&op.Kind, &op.State); err != nil {
		t.Fatalf("read adhoc_operations row %q: %v", operationID, err)
	}
	return op
}

// --- run state store --------------------------------------------------------

type aoSession struct {
	Engine           string `json:"engine"`
	SessionID        string `json:"session_id"`
	Model            string `json:"model"`
	AdapterVersion   string `json:"adapter_version"`
	Principal        string `json:"principal"`
	PortabilityScope string `json:"portability_scope"`
}

type aoVisit struct {
	Adapter     string                   `json:"adapter"`
	Session     aoSession                `json:"session"`
	LaunchNonce string                   `json:"launch_nonce"`
	Mode        string                   `json:"mode"`
	Output      struct{ Content string } `json:"output"`

	Number         uint64 `json:"number"`
	Stage          string `json:"stage"`
	ActorRef       string `json:"actor_ref"`
	SelectedEngine string `json:"selected_engine"`
	IndependentOf  string `json:"independent_of"`
	Status         string `json:"status"`
}

type aoRunState struct {
	RunID     string               `json:"run_id"`
	AuthorRef string               // column author_ref, not part of state_json
	Sessions  map[string]aoSession `json:"affinity_sessions"`
	Visits    []aoVisit            `json:"stage_visits"`
}

func (f aoFixture) runState(t *testing.T, runID string) aoRunState {
	t.Helper()
	db, ok := aoOpenDB(t, f.daemonDB)
	if !ok {
		t.Fatalf("run state store %s does not exist", f.daemonDB)
	}
	defer func() { _ = db.Close() }()
	var (
		authorRef string
		raw       []byte
	)
	query := `SELECT author_ref, state_json FROM run_states`
	args := []any{}
	if runID != "" {
		query += ` WHERE run_id=?`
		args = append(args, runID)
	} else {
		query += ` ORDER BY updated_at DESC LIMIT 1`
	}
	if err := db.QueryRow(query, args...).Scan(&authorRef, &raw); err != nil {
		t.Fatalf("read run_states: %v", err)
	}
	state := aoRunState{}
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatalf("decode run state: %v", err)
	}
	state.AuthorRef = authorRef
	return state
}

// --- large-response helpers -------------------------------------------------

// aoDesignBody builds a fixed-size design-shaped payload for the listing
// subtest. The content is opaque to a listing, which must not embed it.
func aoDesignBody(size int) string {
	const unit = "design detail: bounded listing payload; "
	return strings.Repeat(unit, size/len(unit)+1)[:size]
}

func aoDecode(t *testing.T, body string) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal([]byte(body), &object); err != nil {
		t.Fatalf("decode JSON envelope: %v; payload bytes=%d prefix=%q", err, len(body), aoExcerpt(body))
	}
	return object
}

func aoItems(t *testing.T, object map[string]any) []any {
	t.Helper()
	items, ok := object["items"].([]any)
	if !ok {
		t.Fatalf("envelope missing items array: got %T; keys=%v", object["items"], aoKeys(object))
	}
	return items
}

func aoKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func aoExcerpt(text string) string {
	const limit = 512
	if len(text) > limit {
		return text[:limit] + " [truncated]"
	}
	return text
}
