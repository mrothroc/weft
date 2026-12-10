//go:build unix

package processtest

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestAdhocEnrollArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"--root", "relative"}, {"--root", "."}, {"--root", "/does-not-exist"}, {"--root", "$file"}, {"--root", "/", "extra"}, {"--expected-epoch", "x"}, {"--root", "/", "--db", "other"}, {"--rotate=not-a-bool"}, {"--json=not-a-bool"}} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			_ = newEnrollmentFixture(t)
			if len(args) > 1 && args[1] == "$file" {
				args = append([]string(nil), args...)
				args[1] = filepath.Join(t.TempDir(), "source-file")
				if err := os.WriteFile(args[1], []byte("fixture"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := enrollmentChild(t, "enroll-cli", append([]string{"adhoc", "enroll"}, args...)...)
			var out, diag bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &diag
			e := cmd.Run()
			enrollmentKind(t, out.Bytes(), diag.Bytes(), e, "adhoc_enrollment_invalid_argument")
		})
	}
}

func TestAdhocEnrollRotateExport(t *testing.T) {
	fixture := newIssuerProcessFixture(t, "normal", false)
	f := enrollmentFixture{fixture.root}
	first := f.enroll(t)
	next := f.enroll(t, "--rotate")
	if first.IssuerID != next.IssuerID || first.IssuerEpoch == next.IssuerEpoch {
		t.Fatal("rotation did not advance issuer epoch")
	}
	assertEnrollmentExport(t, f, next)
}

func assertEnrollmentExport(t *testing.T, f enrollmentFixture, next enrollmentResult) {
	t.Helper()
	cmd := enrollmentChild(t, "enroll-cli", "adhoc", "issuer-context", "--plugin", issuerFixtureID, "--root", f.root, "--json")
	var out, diag bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &diag
	if e := cmd.Run(); e != nil {
		t.Fatalf("export: %v %s", e, diag.String())
	}
	var value struct {
		IssuerContext struct {
			Keys map[string]struct {
				IssuerID    string `json:"issuer_id"`
				IssuerEpoch string `json:"issuer_epoch"`
				HistoryOnly bool   `json:"history_only"`
				PublicKey   []byte `json:"public_key"`
			} `json:"keys"`
		} `json:"issuer_context"`
	}
	if e := json.Unmarshal(out.Bytes(), &value); e != nil {
		t.Fatal(e)
	}
	if len(value.IssuerContext.Keys) != 1 {
		t.Fatalf("export did not return exactly one current key: %s", out.String())
	}
	cfg := enrollmentConfig(t, f.root)
	private, e := os.ReadFile(filepath.Join(cfg.IssuerDirectory, next.IssuerEpoch+".key"))
	if e != nil || len(private) != ed25519.PrivateKeySize {
		t.Fatal("retained issuer key missing")
	}
	expectedPublic := ed25519.NewKeyFromSeed(private[:ed25519.SeedSize]).Public().(ed25519.PublicKey)
	for _, key := range value.IssuerContext.Keys {
		if !bytes.Equal(key.PublicKey, expectedPublic) {
			t.Fatal("export public key differs from actual retained signing key")
		}
		if key.IssuerID != next.IssuerID || key.IssuerEpoch != next.IssuerEpoch || key.HistoryOnly {
			t.Fatal("export derived different issuer context")
		}
	}
}
