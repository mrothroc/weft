package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"wefthq.dev/weft/internal/authconfig"
)

const executionCredentialCanary = "synthetic-issued-token-123"

func TestExecutionCredentialObservedHost(t *testing.T) {
	evidence := os.Getenv("WEFT_TEST_AUTH_EVIDENCE")
	if evidence == "" {
		return
	}
	if evidence != "evidence.json" {
		os.Exit(2)
	}
	var events []string
	var eventsMu sync.Mutex
	restore := authconfig.ObserveFileAccess(func(op, path string) { eventsMu.Lock(); defer eventsMu.Unlock(); events = append(events, op+":"+path) })
	os.Args = append([]string{os.Args[0]}, strings.Split(os.Getenv("WEFT_TEST_AUTH_ARGS"), "\n")...)
	Execute()
	restore()
	eventsMu.Lock()
	data, _ := json.Marshal(events)
	eventsMu.Unlock()
	state, err := os.OpenRoot(".")
	if err != nil {
		os.Exit(2)
	}
	file, err := state.OpenFile("evidence.json", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		os.Exit(2)
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	rootErr := state.Close()
	if writeErr != nil || closeErr != nil || rootErr != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func setExecutionCredentialRuntime(t *testing.T) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", directory)
}

func mustAuthWrite(t *testing.T, path, body string) {
	t.Helper()
	// Callers supply absolute names in their temporary fixture. Anchor the
	// write in that parent and open only a basename within it.
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		t.Fatal("fixture file path must be absolute")
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenFile(filepath.Base(path), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString(body)
	closeErr := file.Close()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}

// Every caller uses executionCredentialProject: these environment paths are
// test-owned state roots, including a private TMPDIR, never ambient user state.
func assertExecutionSecretAbsent(t *testing.T, root string, outputs ...string) {
	t.Helper()
	assertExecutionSecretAbsentWithLookup(t, os.Getenv, root, outputs...)
}
