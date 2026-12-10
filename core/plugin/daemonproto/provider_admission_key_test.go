package daemonproto

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

func TestProviderAdmissionKeySelectionDecoder(t *testing.T) {
	raw, err := os.ReadFile("conformancetest/testdata/outside_decision/selection_authorize_request.json")
	if err != nil {
		t.Fatal(err)
	}
	p, err := DecodeOutsideDecisionSelectionAuthorizeParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	p.Authority.Worker.Run.ProviderAdmissionKey = ""
	old, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var missing *executor.MissingProviderAdmissionKeyError
	if _, err = DecodeOutsideDecisionSelectionAuthorizeParams(old); !errors.As(err, &missing) {
		t.Fatal("legacy pool selection did not fail with typed missing key", err)
	}
	// Alter only the optional run field, leaving the authoritative source intact.
	for _, value := range []string{`null`, `42`, `"different-key"`, `"opaque-provider-key-fixture","provider_admission_key":"other"`} {
		changed := p
		worker := *p.Authority.Worker
		changed.Authority.Worker = &worker
		changed.Authority.Worker.Run.ProviderAdmissionKey = "replace-key"
		encoded, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		bad := strings.Replace(string(encoded), `"provider_admission_key":"replace-key"`, `"provider_admission_key":`+value, 1)
		if _, err = DecodeOutsideDecisionSelectionAuthorizeParams([]byte(bad)); err == nil {
			t.Fatal("malformed or mismatched run key accepted")
		}
	}
}
