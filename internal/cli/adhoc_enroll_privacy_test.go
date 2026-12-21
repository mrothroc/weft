//go:build unix

package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestAdhocEnrollSecretsAbsent(t *testing.T) {
	base := captureFixtureInputs()
	t.Parallel()
	f := newEnrollmentFixtureExplicit(t, base)
	cfg := f.seed(t)
	matches, err := filepath.Glob(filepath.Join(cfg.IssuerDirectory, "*.key"))
	if err != nil || len(matches) != 1 {
		t.Fatal("private key fixture missing")
	}
	key, err := os.ReadFile(matches[0])
	if err != nil || len(key) != 64 {
		t.Fatal("invalid private fixture")
	}
	var secrets [][]byte
	for _, private := range [][]byte{key, key[:32]} {
		array := make([]int, len(private))
		for i, b := range private {
			array[i] = int(b)
		}
		encoded, _ := json.Marshal(array)
		secrets = append(secrets, private, []byte(base64.StdEncoding.EncodeToString(private)), []byte(hex.EncodeToString(private)), encoded)
	}
	assertPrivate := func(raw []byte) {
		for _, secret := range secrets {
			if bytes.Contains(raw, secret) {
				t.Fatal("private enrollment material escaped public output")
			}
		}
	}
	f.setenv("WEFT_LOG_LEVEL", "DEBUG")
	for _, args := range [][]string{nil, {"--json=false"}, {"--verbose"}, {"--unknown"}} {
		out, diag, _ := f.invoke(t, args...)
		assertPrivate(out)
		assertPrivate(diag)
	}
	for _, kind := range []string{"unknown-private-kind", "adhoc_enrollment_unavailable", "adhoc_reference_bootstrap_required", "adhoc_reference_journal_rollback"} {
		var output bytes.Buffer
		err := daemonproto.ErrorWithKind("INTERNAL_ERROR", string(key), kind)
		err.Details["nested"] = base64.StdEncoding.EncodeToString(key)
		if e := renderAdhocError(&output, safeEnrollmentError(err)); e != nil {
			t.Fatal(e)
		}
		assertPrivate(output.Bytes())
	}
}
