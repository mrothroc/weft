package e2eutil

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

// cliEnv builds the minimal environment RunCLI hands to the weft binary. It
// starts from nothing rather than inheriting the developer's shell, so cloud
// config cannot leak in. lookup reads the ambient environment — os.LookupEnv in
// RunCLI, a synthetic map in tests — and is the ONLY way ambient values enter,
// which is what lets the SystemRoot rule be tested on every OS.
//
// SystemRoot exists only on Windows, where a subprocess that cannot resolve it
// fails in ways unrelated to the test. It is passed through when the ambient
// environment defines it, and omitted entirely when it does not: a
// present-but-empty "SystemRoot=" assignment is not the same as an unset one.
func cliEnv(lookup func(string) (string, bool), dbPath, home string) []string {
	path := ""
	if v, ok := lookup("PATH"); ok {
		path = v
	}
	env := []string{
		"WEFT_DB=" + dbPath,
		"HOME=" + home,
		"PATH=" + path,
		"WEFT_NO_KEYCHAIN=1",
	}
	if systemRoot, ok := lookup("SystemRoot"); ok {
		env = append(env, "SystemRoot="+systemRoot)
	}
	return env
}

func workerCLIEnv(dbPath, home string) []string {
	return runtimeenv.WorkerEnv(cliEnv(os.LookupEnv, dbPath, home))
}

// RunCLI executes the weft binary with the given args and a per-test database.
// It returns stdout, stderr, and any error.
func RunCLI(t *testing.T, dbPath string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command(HeadBinary(t, "RunCLI"), args...)
	// Use a clean environment to avoid inheriting cloud config from the
	// developer's shell. Only pass WEFT_DB for the test database path
	// and essential system vars.
	// Use a temp HOME with a minimal .weft/config.json to isolate from
	// user/project config. Ensures CLI tests run in basic (local SQLite) mode.
	tmpHome := t.TempDir()
	weftDir := filepath.Join(tmpHome, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "config.json"), []byte(`{"mode":"basic"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// The command runs from an initialized project apart from HOME: HOME
	// serves as a project only after weft init, which these tests do not test.
	cmd.Dir = InitializedProject(t)
	cmd.Env = workerCLIEnv(dbPath, tmpHome)

	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

// MustRunCLI returns stdout after a successful setup command.
func MustRunCLI(t *testing.T, dbPath string, args ...string) string {
	t.Helper()
	stdout, stderr, err := RunCLI(t, dbPath, args...)
	RequireCommandSuccess(t, append([]string{HeadBinary(t, "MustRunCLI")}, args...), stdout, stderr, err)
	return stdout
}

// RequireCommandSuccess reports a failed command before callers parse stdout.
func RequireCommandSuccess(t *testing.T, argv []string, stdout, stderr string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("command argv=%q failed: %v\nstderr: %q\nstdout: %q", argv, err, stderr, stdout)
	}
}

// InitializedProject returns a new project directory carrying the project-root
// marker weft init writes, so commands resolve it as a project.
func InitializedProject(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	MarkProjectInitialized(t, root)
	return root
}

// MarkProjectInitialized publishes the project-root marker under root/.weft
// through the same writer weft init uses, leaving existing state in place.
func MarkProjectInitialized(t *testing.T, root string) {
	t.Helper()
	// A git root is already a project; a marker there would only be an
	// uncommitted file in the fixture's repository.
	if _, err := os.Lstat(filepath.Join(root, ".git")); err == nil {
		return
	}
	state := filepath.Join(root, storepaths.DirName)
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	opened, err := os.OpenRoot(state)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = opened.Close() }()
	if err := storepaths.PublishProjectMarker(opened); err != nil {
		t.Fatal(err)
	}
}

// testDB returns a database path inside the test's temp directory.
func TestDB(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "test.db")
}

// ExtractID reads the top-level id string from a plugin-proxy JSON object,
// regardless of key order or nested metadata. It also supports the legacy
// tabwriter text format ("ID:          <value>").
func ExtractID(t *testing.T, output string) string {
	t.Helper()
	trimmed := strings.TrimSpace(output)
	if strings.HasPrefix(trimmed, "{") {
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &object); err != nil {
			t.Fatalf("could not decode CLI JSON object: %v\noutput: %q", err, output)
		}
		var id string
		if err := json.Unmarshal(object["id"], &id); err != nil || id == "" {
			t.Fatalf("CLI JSON object has no non-empty top-level id string:\noutput: %q", output)
		}
		return id
	}
	// Legacy tabwriter format.
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "ID:") {
			id := strings.TrimSpace(strings.TrimPrefix(line, "ID:"))
			if id != "" {
				return id
			}
		}
	}
	t.Fatalf("could not extract ID from output: %q", output)
	return ""
}

// listItem is the subset of a listed entity the filter assertions read.
type ListItem struct {
	ID string `json:"id"`
}

// listItemIDs runs `<tool> list --json` with the given filter args and returns
// the ids in the envelope's items array. It fails the test on a command error
// or a malformed envelope so the assertions below operate on structured
// output, never on a substring of the rendered table.
func ListItemIDs(t *testing.T, dbPath, tool string, args ...string) []string {
	t.Helper()
	listArgs := append([]string{tool, "list", "--json"}, args...)
	stdout, stderr, err := RunCLI(t, dbPath, listArgs...)
	if err != nil {
		t.Fatalf("%s list %v: %v\nstderr: %s", tool, args, err, stderr)
	}
	// Items is a pointer so a missing key is distinguishable from an empty
	// page: a renamed or absent key would otherwise decode as zero rows and
	// make every expected-empty assertion pass without evaluating anything.
	var env struct {
		Items *[]ListItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("%s list %v: decode envelope: %v\nstdout: %q", tool, args, err, stdout)
	}
	if env.Items == nil {
		t.Fatalf("%s list %v: envelope has no items array\nstdout: %q", tool, args, stdout)
	}
	ids := make([]string, 0, len(*env.Items))
	for _, item := range *env.Items {
		ids = append(ids, item.ID)
	}
	return ids
}

// assertItemIDs compares two id lists as sets (order-independent) and names
// the filter under test in the failure message.
func AssertItemIDs(t *testing.T, label string, got, want []string) {
	t.Helper()
	gotSorted := slices.Sorted(slices.Values(got))
	wantSorted := slices.Sorted(slices.Values(want))
	if !slices.Equal(gotSorted, wantSorted) {
		t.Errorf("%s: got ids %v, want %v", label, gotSorted, wantSorted)
	}
}
