package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "wefthq.dev/weft/core/plugin/transport"
)

func TestIssuerContextStaticAndArgumentRefusals(t *testing.T) {
	for _, name := range []string{"help", "completion", "missing-plugin", "missing-root", "relative-root", "missing-directory", "db", "positional", "unknown-flag", "malformed-json"} {
		t.Run(name, func(t *testing.T) {
			f := newIssuerProcessFixture(t, "", false)
			base := []string{"adhoc", "issuer-context"}
			args := append(base, "--plugin", issuerFixtureID, "--root", f.root, "--json")
			success := false
			switch name {
			case "help":
				args, success = []string{"--verbose", "adhoc", "issuer-context", "--help"}, true
			case "completion":
				args, success = []string{"__complete", "adhoc", "issuer-context", "--pl"}, true
			case "missing-plugin":
				args = append(base, "--root", f.root, "--json")
			case "missing-root":
				args = append(base, "--plugin", issuerFixtureID, "--json")
			case "relative-root":
				args = append(base, "--plugin", issuerFixtureID, "--root", "relative", "--json")
			case "missing-directory":
				args = append(base, "--plugin", issuerFixtureID, "--root", filepath.Join(f.root, "absent"), "--json")
			case "db":
				args = append(args, "--db", filepath.Join(f.root, "alternate.db"))
			case "positional":
				args = append(args, "extra")
			case "unknown-flag":
				args = append(args, "--unknown")
			case "malformed-json":
				args = append(args, "--json=not-a-bool")
			}
			out, diagnostic, err := f.commandArgs(t, args...)
			if success {
				if err != nil || len(out) == 0 {
					t.Fatal("static inspection entry failed")
				}
			} else {
				if err == nil || len(out) != 0 {
					t.Fatal("invalid arguments emitted success")
				}
				var envelope struct {
					Error wire.ProtocolError `json:"error"`
				}
				decoder := json.NewDecoder(bytes.NewReader(diagnostic))
				if err := decoder.Decode(&envelope); err != nil {
					t.Fatal("argument refusal was not JSON")
				}
				if decoder.Decode(new(any)) != io.EOF || envelope.Error.ErrorKind() != "adhoc_issuer_context_invalid_argument" || envelope.Error.Code != "INVALID_PARAMS" {
					t.Fatal("argument refusal broke the single-object typed contract")
				}
			}
			if _, err := readIssuerFixtureFile(f.trace + ".secret"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("static/invalid invocation started the provider")
			}
		})
	}
}

func TestIssuerContextHumanOutputPrivate(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newIssuerProcessFixture(t, "", true, base)
	out, diagnostic, err := f.commandArgs(t, "adhoc", "issuer-context", "--plugin", issuerFixtureID, "--root", f.root, "--json=false", "--verbose")
	if err != nil || len(diagnostic) != 0 || !strings.Contains(string(out), "Verifier key ID:") {
		t.Fatal("human output failed its private labeled contract")
	}
	secret, err := readIssuerFixtureFile(f.trace + ".secret")
	if err != nil {
		t.Fatal(err)
	}
	assertIssuerSecretsAbsent(t, out, diagnostic, append(f.privateReferences, secret)...)
	entries, err := os.ReadDir(f.cfg.IssuerDirectory)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".key") {
			private, err := readIssuerFixtureFile(filepath.Join(f.cfg.IssuerDirectory, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			assertIssuerSecretsAbsent(t, out, diagnostic, private, private[:32])
		}
	}
}

func TestIssuerContextPhysicalAliasAndRestartStable(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newIssuerProcessFixture(t, "", true, base)
	first, diagnostic, err := f.command(t, issuerFixtureID)
	if err != nil || len(diagnostic) != 0 {
		t.Fatal("initial physical-root export failed")
	}
	alias := filepath.Join(t.TempDir(), "source-alias")
	if err := os.Symlink(f.root, alias); err != nil {
		t.Fatal(err)
	}
	second, diagnostic, err := f.commandArgs(t, "adhoc", "issuer-context", "--plugin", issuerFixtureID, "--root", alias, "--json")
	if err != nil || len(diagnostic) != 0 || !bytes.Equal(first, second) {
		t.Fatal("fresh host or physical-root alias changed persistent issuer context")
	}
}
