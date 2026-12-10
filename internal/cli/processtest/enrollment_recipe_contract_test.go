//go:build unix

package processtest

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func testEnrollmentRecipeAnchorMismatch(t *testing.T) {
	const childEnv = "GO_WEFT_TEST_ENROLLMENT_ANCHOR_CHILD"
	if os.Getenv(childEnv) == "1" {
		_ = buildEnrollmentOverlay(t)
		return
	}

	// The key-sync edit above this anchor adds lines during synthesis. The
	// diagnostic must still name the corresponding input lines.
	const name = "internal/daemon/adhoclease/issuer.go"
	const anchor = "return issuerKeyID(epoch, key)"
	source := cliartifact.RepositoryPath(name)
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	original := string(raw)
	at := strings.Index(original, anchor)
	if at < 0 {
		t.Fatal("missing original directory-sync anchor")
	}
	line := strings.Count(original[:at], "\n") + 1
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, replacement string
		matches           int
	}{
		{"missing", "return issuerKeyIDMutant(epoch, key)", 0},
		{"ambiguous", anchor + "\n\t" + anchor, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			private, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := private.Close(); err != nil {
					t.Error(err)
				}
			}()
			mutant, overlay, metrics := filepath.Join(dir, "issuer.go"), filepath.Join(dir, "overlay.json"), filepath.Join(dir, "metrics.jsonl")
			changed := strings.Replace(original, anchor, tc.replacement, 1)
			if err := private.WriteFile("issuer.go", []byte(changed), 0600); err != nil {
				t.Fatal(err)
			}
			spec, err := json.Marshal(struct{ Replace map[string]string }{map[string]string{source: mutant}})
			if err != nil {
				t.Fatal(err)
			}
			if err := private.WriteFile("overlay.json", spec, 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestEnrollmentSharedContracts$/^recipe_anchor_mismatch$")
			cmd.Env = append(os.Environ(), childEnv+"=1", "GO_WEFT_ENROLL_MUTANT_OVERLAY="+overlay, "WEFT_CLIARTIFACT_PROOF_METRICS="+metrics)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("invalid recipe accepted: %s", out)
			}
			want := fmt.Sprintf("enrollment overlay anchor mismatch: recipe=%q fault=%q file=%q anchor=%q matches=%d (want 1)",
				"enrollment-overlay", "directory_sync", name, anchor, tc.matches)
			want += fmt.Sprintf("\n  expected %s:%d: %q", name, line, strings.Split(original, "\n")[line-1])
			lines := strings.Split(changed, "\n")
			if tc.matches == 0 {
				for i := line - 1; i <= line+1; i++ {
					want += fmt.Sprintf("\n  nearest %s:%d: %q", mutant, i, lines[i-1])
				}
			} else {
				for i := line; i <= line+1; i++ {
					want += fmt.Sprintf("\n  matched %s:%d: %q", mutant, i, lines[i-1])
				}
			}
			rendered := strings.Split(string(out), "\n")
			for i, text := range rendered {
				rendered[i] = strings.TrimLeft(text, " \t")
			}
			if !strings.Contains(strings.Join(rendered, "\n"), strings.ReplaceAll(want, "\n  ", "\n")) {
				t.Fatalf("anchor refusal\n got: %s\nwant: %s", out, want)
			}
			report, err := os.ReadFile(metrics)
			if err != nil {
				t.Fatal(err)
			}
			var result struct {
				Compiles int
				Records  []json.RawMessage
			}
			if err := json.Unmarshal(report, &result); err != nil || result.Compiles != 0 || len(result.Records) != 0 {
				t.Fatalf("anchor mismatch reached compile: %s (%v)", report, err)
			}
		})
	}
}
