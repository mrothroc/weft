package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocEnrollCommandSurface(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"adhoc", "enroll"})
	if err != nil || cmd == nil || cmd.Name() != "enroll" {
		t.Fatalf("host enrollment command is not registered: %v", err)
	}
	for _, name := range []string{"root", "rotate", "json"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("enroll is missing flag --%s", name)
		}
	}
	for _, name := range []string{"plugin", "force", "expected-epoch", "finalize"} {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("enroll exposes an unapproved flag --%s", name)
		}
	}
}

func TestAdhocEnrollFixtureIsolationControl(t *testing.T) {
	temporary, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"HOME", "WEFT_BUNDLED_PLUGIN_CACHE", runtimepath.Env} {
		path, err := filepath.EvalSymlinks(os.Getenv(name))
		if err != nil {
			t.Fatalf("fixture %s is not an existing isolated path: %v", name, err)
		}
		relative, err := filepath.Rel(temporary, path)
		if err != nil || relative == "." || !filepath.IsLocal(relative) {
			t.Fatalf("fixture %s is outside the temporary namespace", name)
		}
	}
	if os.Getenv(runtimepath.AuthorityEnv) != "" {
		t.Fatal("runtimeenv retained the operator authority-root override")
	}
}

func TestAdhocEnrollStaticEntry(t *testing.T) {
	for _, args := range [][]string{{"--verbose", "adhoc", "enroll", "--help"}, {"adhoc", "enroll", "--root", "/", "--json=false"}, {"adhoc", "enroll", "--", "extra"}, {"adhoc", "enroll", "--rotate=false"}, {"adhoc", "unknown"}, {"__complete", "adhoc", "enroll", "--"}} {
		if !issuerContextInvocation(resolveInvocation(rootCmd, args)) {
			t.Fatal("host enrollment entered ordinary startup", args)
		}
	}
	if issuerContextInvocation(resolveInvocation(rootCmd, []string{"--db", "adhoc", "version"})) {
		t.Fatal("unrelated flag value selected host ad hoc entry")
	}
}

func TestAdhocEnrollOperatorDocs(t *testing.T) {
	for _, path := range []string{"../../docs/architecture/adhoc-issuer-context.md", "../mcp/docs/executor-adapters.md"} {
		raw, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		contract := "the provider keeps the allowlisted issuer records in a write-restricted store that the provider's runtime reads but cannot write, and provisions them from the exported issuer context"
		if !strings.Contains(strings.Join(strings.Fields(string(raw)), " "), contract) {
			t.Errorf("%s is missing the public provider provisioning contract", path)
		}
		for _, clause := range []string{"preferred", "weft adhoc enroll --root", "two rotations", "uncertain result", "No engine-free finalize", "weft tasks dispatch --placement adhoc --root", "--executor <engine> --prompt", "ENROLLING", "PREPARED", "inconsistent witness", "durably requests drain", "blocks new", "provider scope", "opaque", "inconsistent", "WEFT_ADHOC_AUTHORITY_ROOT"} {
			if !bytes.Contains(raw, []byte(clause)) {
				t.Errorf("%s is missing enrollment clause %q", path, clause)
			}
		}
	}
}
