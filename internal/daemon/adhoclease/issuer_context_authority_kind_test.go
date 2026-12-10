package adhoclease_test

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// issuerContextKind extracts the typed error kind from an OpenExistingIssuer or
// ReferenceBootstrapForKey failure. An untyped error has no kind to assert.
func issuerContextKind(err error) string {
	var typed interface{ ErrorKind() string }
	if !errors.As(err, &typed) {
		return ""
	}
	return typed.ErrorKind()
}

// TestOpenExistingIssuerAuthorityFailureKinds pins the kind of each authority
// path refusal. A missing path names the absent authority root; a present but
// unsafe path is a safety refusal; only a genuine witness-vs-journal divergence
// is a continuity rollback.
func TestOpenExistingIssuerAuthorityFailureKinds(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, f *fixture)
		want   string
	}{
		{
			name: "absent issuer directory",
			mutate: func(t *testing.T, f *fixture) {
				t.Helper()
				if err := os.RemoveAll(f.config.IssuerDirectory); err != nil {
					t.Fatal(err)
				}
			},
			want: "adhoc_issuer_authority_absent",
		},
		{
			name: "absent journal file",
			mutate: func(t *testing.T, f *fixture) {
				t.Helper()
				if err := os.Remove(f.config.Path); err != nil {
					t.Fatal(err)
				}
			},
			want: "adhoc_issuer_context_missing",
		},
		{
			name: "non-private issuer directory",
			mutate: func(t *testing.T, f *fixture) {
				t.Helper()
				if err := os.Chmod(f.config.IssuerDirectory, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			want: "adhoc_issuer_authority_unsafe",
		},
		{
			name: "non-regular configured path",
			mutate: func(t *testing.T, f *fixture) {
				t.Helper()
				if err := os.Remove(f.config.Path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(f.config.Path, 0o700); err != nil {
					t.Fatal(err)
				}
			},
			want: "adhoc_issuer_authority_unsafe",
		},
		{
			name: "non-regular issuer path",
			mutate: func(t *testing.T, f *fixture) {
				t.Helper()
				if err := os.RemoveAll(f.config.IssuerDirectory); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(f.config.IssuerDirectory, []byte("not a directory"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			want: "adhoc_issuer_authority_unsafe",
		},
		{
			name: "genuine journal rollback",
			mutate: func(t *testing.T, f *fixture) {
				t.Helper()
				var raw []byte
				if err := f.db.QueryRow(`SELECT head FROM adhoc_continuity WHERE id=1`).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var head map[string]any
				if err := json.Unmarshal(raw, &head); err != nil {
					t.Fatal(err)
				}
				head["sequence"] = float64(1)
				changed, err := json.Marshal(head)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := f.db.Exec(`UPDATE adhoc_continuity SET head=? WHERE id=1`, changed); err != nil {
					t.Fatal(err)
				}
			},
			want: "adhoc_reference_journal_rollback",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.mutate(t, f)
			reader, err := adhoclease.OpenExistingIssuer(t.Context(), f.config)
			if err == nil {
				_, err = reader.ReferenceBootstrapForKey(t.Context(), "provider", "")
				err = errors.Join(err, reader.Close())
			}
			if got := issuerContextKind(err); got != tc.want {
				t.Fatalf("kind = %q, want %q (err=%v)", got, tc.want, err)
			}
		})
	}
}
