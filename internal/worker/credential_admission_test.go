package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"wefthq.dev/weft/internal/redaction"
)

func TestCredentialAdmissionBeforeSave(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_TEST_CREDENTIAL_ADMISSION", "")
	for name, save := range map[string]func(Credential) error{
		"environment": EnvSource{EnvVar: "WEFT_TEST_CREDENTIAL_ADMISSION"}.Save,
		"file":        FileCredentialSource{WorkerID: "admission-worker"}.Save,
		"keychain":    KeychainCredentialSource{WorkerID: "admission-worker", backend: newMemoryKeyring()}.Save,
	} {
		t.Run(name, func(t *testing.T) {
			err := save(Credential{WorkerID: "admission-worker", AccessToken: "short"})
			var unsafe *redaction.UnsafeSecretError
			if !errors.As(err, &unsafe) {
				t.Fatalf("missing typed refusal: %v", err)
			}
		})
	}
	if os.Getenv("WEFT_TEST_CREDENTIAL_ADMISSION") != "" {
		t.Fatal("unsafe credential published")
	}
}

func TestCredentialAdmissionExcludesMetadata(t *testing.T) {
	for _, fields := range []string{
		`"worker_id":"w"`,
		`"scope_id":"s"`,
		`"tenant_id":"t"`,
		`"attributes":{"scope_id":"s"}`,
		`"attributes":{"tenant_id":"t"}`,
		`"attributes":{"label":"x"}`,
	} {
		raw := `{"access_token":"provider-access-token-control","refresh_token":"provider-refresh-token-control",` + fields + `}`
		var got Credential
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("metadata refused: %v", err)
		}
		before, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if err := got.Admit(); err != nil {
			t.Fatalf("metadata refused or rewritten: %v", err)
		}
		after, err := json.Marshal(got)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("non-secret metadata rewritten")
		}
	}
}
