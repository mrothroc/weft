//go:build darwin || linux

package processtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

type readJSONProject struct{ root, home string }

func newReadJSONProject(t *testing.T) readJSONProject {
	t.Helper()
	f := readJSONProject{root: assertMarkerFreeAncestry(t, t.TempDir()), home: t.TempDir()}
	cliFixtureGit(t, f.root, "init", "--quiet")
	f.must(t, "init")
	return f
}

func (f readJSONProject) run(t *testing.T, args ...string) (stdout, stderr []byte, code int) {
	t.Helper()
	cmd := storeCommand(t, f.root, f.home, args...)
	cmd.Env = append(cmd.Env, "PATH=/usr/bin:/bin")
	var out, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return out.Bytes(), diagnostic.Bytes(), cmd.ProcessState.ExitCode()
}

func (f readJSONProject) must(t *testing.T, args ...string) []byte {
	t.Helper()
	out, diagnostic, code := f.run(t, args...)
	if code != 0 {
		t.Fatalf("weft %s: exit=%d stdout=%q stderr=%q", strings.Join(args, " "), code, out, diagnostic)
	}
	return out
}

func (f readJSONProject) id(t *testing.T, args ...string) string {
	t.Helper()
	var result struct {
		ID string `json:"id"`
	}
	out := f.must(t, args...)
	if err := json.Unmarshal(out, &result); err != nil || result.ID == "" {
		t.Fatalf("weft %v: expected an ID, got %s (%v)", args, out, err)
	}
	return result.ID
}

func (f readJSONProject) write(t *testing.T, name, content string, perm os.FileMode) {
	t.Helper()
	path := filepath.Join(f.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), perm); err != nil {
		t.Fatal(err)
	}
}

var readCommandName = regexp.MustCompile(`^(list|get|search)([_-].+)?$`)

func (f readJSONProject) liveReadPaths(t *testing.T) []string {
	t.Helper()
	// Acquire the CLI artifact once so concurrent workers never need to fail the test
	// from a non-test goroutine.
	if _, err := cliartifact.CLIExecutable(); err != nil {
		t.Fatal(err)
	}
	workers := min(4, runtime.GOMAXPROCS(0))
	if workers < 1 {
		workers = 1
	}
	var paths []string
	// Walk the command tree one level at a time; children are independent, so a
	// node's completion never depends on how another node's completion is ordered.
	level := [][]string{nil}
	for len(level) > 0 {
		type completed struct {
			children [][]string
			read     []string
			err      error
		}
		results := make([]completed, len(level))
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for i, path := range level {
			wg.Add(1)
			go func(i int, path []string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				children, read, err := f.completePath(t, path)
				results[i] = completed{children: children, read: read, err: err}
			}(i, path)
		}
		wg.Wait()
		var (
			next [][]string
			errs []error
		)
		for _, result := range results {
			if result.err != nil {
				errs = append(errs, result.err)
				continue
			}
			paths = append(paths, result.read...)
			next = append(next, result.children...)
		}
		if len(errs) > 0 {
			t.Fatalf("live completion failed: %v", errors.Join(errs...))
		}
		level = next
	}
	slices.Sort(paths)
	if len(paths) == 0 {
		t.Fatal("live completion discovered no read commands")
	}
	return paths
}

// completePath returns one command node's completion children and the read paths
// among them. It mirrors must/run but reports errors instead of calling t.Fatal,
// so it is safe from the worker goroutines that walk independent branches.
func (f readJSONProject) completePath(t *testing.T, path []string) (children [][]string, read []string, err error) {
	t.Helper()
	cmd, err := storeCommandErr(t, f.root, f.home, append(append([]string{"__complete"}, path...), "")...)
	if err != nil {
		return nil, nil, fmt.Errorf("__complete %s: %w", strings.Join(path, " "), err)
	}
	cmd.Env = append(cmd.Env, "PATH=/usr/bin:/bin")
	var out, diagnostic bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &diagnostic
	if runErr := cmd.Run(); runErr != nil && cmd.ProcessState == nil {
		return nil, nil, runErr
	}
	if code := cmd.ProcessState.ExitCode(); code != 0 {
		return nil, nil, fmt.Errorf("__complete %s: exit=%d stdout=%q stderr=%q", strings.Join(path, " "), code, out.Bytes(), diagnostic.Bytes())
	}
	for line := range strings.SplitSeq(out.String(), "\n") {
		name, _, described := strings.Cut(line, "\t")
		if !described || name == "help" || name == "completion" {
			continue
		}
		child := append(slices.Clone(path), name)
		if readCommandName.MatchString(name) && !strings.HasPrefix(name, "get_or_create") && !strings.HasPrefix(name, "get-or-create") {
			read = append(read, strings.Join(child, " "))
		}
		children = append(children, child)
	}
	return children, read, nil
}

type jsonReadCase struct {
	path  string
	args  []string
	check func(*testing.T, []byte)
}

func expectJSONField(key string, want any) func(*testing.T, []byte) {
	return func(t *testing.T, out []byte) {
		t.Helper()
		var obj map[string]any
		if err := json.Unmarshal(out, &obj); err != nil {
			t.Fatalf("expected a JSON object, got %s: %v", out, err)
		}
		got, exists := obj[key]
		if !exists || (want != nil && !reflect.DeepEqual(got, want)) {
			t.Fatalf("expected JSON field %q (%v), got %s", key, want, out)
		}
	}
}

func expectJSONArray(key, value string) func(*testing.T, []byte) {
	return func(t *testing.T, out []byte) {
		t.Helper()
		var rows []map[string]any
		if err := json.Unmarshal(out, &rows); err != nil || rows == nil {
			t.Fatalf("expected an array, got %s (%v)", out, err)
		}
		if key == "" {
			if len(rows) != 0 {
				t.Fatalf("expected an empty array, got %s", out)
			}
			return
		}
		for _, row := range rows {
			if row[key] == value {
				return
			}
		}
		t.Fatalf("array lacks %s=%q: %s", key, value, out)
	}
}

func TestReadJSONOutput(t *testing.T) {
	cliartifact.ParallelProcess(t)
	f := newReadJSONProject(t)
	registry := f.registry(t)
	cases := seedReadJSONCases(t, f, registry)
	t.Run("plugin search empty", func(t *testing.T) {
		out := f.must(t, "plugin", "search", "no-matches", "--registry", registry, "--output-format", "json")
		expectJSONArray("", "")(t, out)
	})
	available := f.liveReadPaths(t)
	var expected []string
	for _, row := range cases {
		expected = append(expected, row.path)
	}
	slices.Sort(expected)
	if !slices.Equal(available, expected) {
		t.Errorf("live read paths differ from fixture\n got: %v\nwant: %v", available, expected)
	}
	for _, row := range cases {
		name := strings.Join(append(strings.Fields(row.path), row.args...), " ")
		t.Run(name, func(t *testing.T) {
			args := append(strings.Fields(row.path), row.args...)
			out, stderr, code := f.run(t, append(args, "--output-format", "json")...)
			if code != 0 || !json.Valid(out) {
				t.Fatalf("weft %s --output-format json: exit=%d, expected one JSON value, stdout=%q stderr=%q", name, code, out, stderr)
			}
			row.check(t, out)
		})
	}
	for _, args := range [][]string{
		{"docs", "get", "platform-overview", "--provenance"}, {"docs", "list"},
		{"plugin", "list"}, {"workspace", "list"},
	} {
		t.Run(strings.Join(args[:2], " ")+" aliases", func(t *testing.T) {
			long := f.must(t, append(slices.Clone(args), "--output", "json")...)
			short := f.must(t, append(slices.Clone(args), "-o", "json")...)
			canonical := f.must(t, append(slices.Clone(args), "--output-format", "json")...)
			if !json.Valid(long) || !bytes.Equal(long, short) || !bytes.Equal(long, canonical) {
				t.Fatalf("selectors disagree: --output=%s -o=%s --output-format=%s", long, short, canonical)
			}
		})
	}
}

func seedReadJSONCases(t *testing.T, f readJSONProject, registry string) []jsonReadCase {
	t.Helper()
	project := f.id(t, "projects", "create", "--name", "JSON fixture")
	scope := []string{"--project-id", project}
	release := f.id(t, "releases", "create", "--name", "JSON release", "--project-id", project)
	epic := f.id(t, "epics", "create", "--name", "JSON epic", "--project-id", project)
	journey := f.id(t, "journeys", "create", "--name", "JSON journey", "--epic-id", epic)
	task := f.id(t, "tasks", "create", "--name", "JSON task", "--project-id", project)
	design := f.id(t, "designs", "store", "--task-id", task, "--agent-id", "fixture",
		"--problem-analysis", "Fixture.", "--proposed-solution", "Fixture.", "--implementation-plan", "Fixture.",
		"--technical-decisions", "Fixture.", "--testing-strategy", "Fixture.", "--risk-assessment", "Fixture.")
	decision := f.id(t, "decisions", "create", "--project-id", project, "--title", "readjsonmarker",
		"--description", "Fixture decision.", "--type", "technical", "--rationale", "Fixture.", "--decided-by", "agent")
	f.must(t, "workspace", "create", "read-json-workspace")
	f.write(t, ".weft/doc-generators.yaml", "version: 1\ngenerators: {}\n", 0600)
	query := append(slices.Clone(scope), "--query", "readjsonmarker")
	get := func(tool, flag, id string) jsonReadCase {
		return jsonReadCase{tool + " get", []string{flag, id}, expectJSONField("id", id)}
	}
	page := expectJSONField("items", nil)
	taskID := []string{"--task-id", task}
	// Dependency reads may represent the empty collection as null.
	emptyDeps := func(t *testing.T, out []byte) {
		t.Helper()
		if bytes.Equal(bytes.TrimSpace(out), []byte("null")) {
			return
		}
		expectJSONArray("", "")(t, out)
	}
	return []jsonReadCase{
		{"config get", []string{"export.enabled"}, func(t *testing.T, out []byte) {
			if string(bytes.TrimSpace(out)) != "false" {
				t.Fatalf("expected boolean false, got %s", out)
			}
		}},
		{"config list", nil, expectJSONField("export.enabled", false)},
		{"docs get", []string{"platform-overview"}, expectJSONField("topic", "platform-overview")},
		{"docs list", nil, expectJSONArray("name", "platform-overview")},
		{"plugin list", nil, expectJSONArray("name", "weft-local")},
		{"plugin search", []string{"fixture", "--registry", registry}, expectJSONArray("name", "read-json-fixture")},
		{"skill list", nil, expectJSONArray("stem", "doc-currency")},
		{"worker list", nil, expectJSONField("workers", []any{})},
		{"worker fleet list", []string{"--config", f.fleetConfig(t)}, expectJSONField("enrollments", []any{})},
		{"workspace list", nil, expectJSONArray("name", "read-json-workspace")},
		get("decisions", "--decision-id", decision),
		{"decisions list", scope, page},
		{"decisions search", query, page},
		get("designs", "--design-id", design),
		{"designs get_by_task", taskID, expectJSONField("task_id", task)},
		{"designs list", scope, page},
		{"doc-regions list", []string{"--output", "json"}, expectJSONField("operation", "list")},
		get("epics", "--epic-id", epic),
		{"epics list", scope, page},
		get("journeys", "--journey-id", journey),
		{"journeys list", scope, page},
		get("knowledge", "--decision-id", decision),
		{"knowledge search", query, expectJSONField("query", "readjsonmarker")},
		get("projects", "--project-id", project),
		{"projects list", nil, page},
		get("releases", "--release-id", release),
		{"releases list", scope, page},
		{"releases list_deps", []string{"--release-id", release}, emptyDeps},
		get("tasks", "--task-id", task),
		{"tasks list", scope, page},
		{"tasks list_deps", taskID, emptyDeps},
		{"tasks list_escalations", taskID, expectJSONField("data", nil)},
		{"tasks list_gate_evaluations", taskID, expectJSONField("task_id", task)},
		{"tasks list_queue", scope, page},
		{"tasks list_status_history", taskID, expectJSONField("task_id", task)},
		{"tasks list_work_logs", taskID, expectJSONArray("", "")},
	}
}

// fleetConfig writes an empty operator fleet configuration outside the
// checkout, naming this fixture's physical project root.
func (f readJSONProject) fleetConfig(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(f.root)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]any{"project_root": root, "workers": map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(assertMarkerFreeAncestry(t, t.TempDir()), "fleet.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *readJSONProject) registry(t *testing.T) string {
	t.Helper()
	const index = `{"plugins":[{"name":"read-json-fixture","version":"1.0.0","description":"Registry fixture"}]}`
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, index)
	})}}
	server.Start()
	t.Cleanup(server.Close)
	return server.URL
}
