package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestIssuerContextCommandRegistered(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"adhoc", "issuer-context"})
	if err != nil || cmd == nil || cmd.Name() != "issuer-context" {
		t.Fatalf("missing issuer-context command: %v", err)
	}
	for _, name := range []string{"root", "plugin", "json"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("missing flag %s", name)
		}
	}
}

func TestIssuerContextRefusesRedirectedJournalBeforeSpawn(t *testing.T) {
	f := newIssuerProcessFixture(t, "", true)
	outside := t.TempDir()
	journal := filepath.Join(f.root, ".weft", "daemon.db")
	raw, err := readIssuerFixtureFile(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeIssuerFixtureFile(filepath.Join(outside, "daemon.db"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	files, err := os.OpenRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if err := files.Remove(".weft/daemon.db"); err != nil {
		t.Fatal(err)
	}
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "daemon.db"), journal); err != nil {
		t.Fatal(err)
	}
	before := issuerTreeSnapshot(t, []string{outside})
	_, err = exportIssuerContext(t.Context(), f.root, issuerFixtureID, runtimepath.Capture())
	var typed interface{ ErrorKind() string }
	if !errors.As(err, &typed) || typed.ErrorKind() != "adhoc_reference_scope_mismatch" {
		t.Fatal("redirected journal was not refused before SQLite open")
	}
	if _, err := readIssuerFixtureFile(f.trace + ".secret"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("provider started before redirected-journal refusal")
	}
	after := issuerTreeSnapshot(t, []string{outside})
	if len(before) != len(after) {
		t.Fatal("redirected journal acquired SQLite sidecars")
	}
	for name, file := range before {
		if after[name] != file {
			t.Fatal("redirected journal changed during refusal")
		}
	}
}

func TestIssuerContextStaticEntry(t *testing.T) {
	for _, args := range [][]string{{"adhoc", "issuer-context", "--json"}, {"--verbose", "adhoc", "issuer-context", "--help"}, {"adhoc", "--help"}, {"__complete", "adhoc", "issuer-context", "--"}} {
		if !issuerContextInvocation(resolveInvocation(rootCmd, args)) {
			t.Fatal("inspection routed through ordinary startup", args)
		}
	}
	if issuerContextInvocation(resolveInvocation(rootCmd, []string{"--db", "adhoc", "version"})) {
		t.Fatal("flag value mistaken for inspection command")
	}
}

func TestIssuerContextErrorRejectsProviderDiagnosticKind(t *testing.T) {
	var output bytes.Buffer
	marker := "provider-private-reference"
	err := renderIssuerContextError(&output, &plugin.ProtocolError{Code: "INTERNAL", Message: marker, Details: map[string]any{"error_kind": "adhoc_issuer_context_" + marker, "nested": marker}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(output.Bytes(), []byte(marker)) {
		t.Fatal("provider diagnostic kind escaped public error")
	}
}
