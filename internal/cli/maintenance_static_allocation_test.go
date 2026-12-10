//go:build unix

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestM0AdhocStaticRefusalDoesNotAllocateTracking(t *testing.T) {
	for _, kind := range []string{"enroll-overlap", "enroll-argument", "issuer-argument"} {
		t.Run(kind, func(t *testing.T) {
			fixture := newEnrollmentFixture(t)
			t.Setenv("HOME", fixture.root)
			t.Setenv("USERPROFILE", fixture.root)
			t.Setenv(runtimepath.AuthorityEnv, "")
			args := []string{"adhoc", "enroll", "--root", fixture.root, "--json"}
			want := "adhoc_reference_bootstrap_required"
			switch kind {
			case "enroll-argument":
				args = []string{"adhoc", "enroll", "--root", "relative", "--json"}
				want = "adhoc_enrollment_invalid_argument"
			case "issuer-argument":
				args = []string{"adhoc", "issuer-context", "--root", fixture.root, "--json"}
				want = "adhoc_issuer_context_invalid_argument"
			}
			if !issuerContextInvocation(resolveInvocation(rootCmd, args)) {
				t.Fatal("static administrative route not selected")
			}
			child := enrollmentChild(t, "enroll-cli", args...)
			child.Dir = fixture.root
			var output, diagnostic bytes.Buffer
			child.Stdout = &output
			child.Stderr = &diagnostic
			err := child.Run()
			if err == nil || output.Len() != 0 || !bytes.Contains(diagnostic.Bytes(), []byte(want)) {
				t.Fatalf("wrong static refusal: %v %s %s", err, output.Bytes(), diagnostic.Bytes())
			}
			layout, err := runtimepath.Current()
			if err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Lstat(filepath.Join(layout.Root, "maintenance"))
			entries, readErr := os.ReadDir(fixture.root)
			t.Logf("static route=%t tracking_created=%t source_entries=%v", issuerContextInvocation(resolveInvocation(rootCmd, args)), statErr == nil, entries)
			if !os.IsNotExist(statErr) || readErr != nil || len(entries) != 0 {
				t.Fatalf("static refusal allocated state: %v %v %v", entries, statErr, readErr)
			}
		})
	}
}
