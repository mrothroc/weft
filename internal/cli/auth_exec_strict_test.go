package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"wefthq.dev/weft/core/jsonstrict"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

func TestCredentialProviderStrictClassification(t *testing.T) {
	for _, tc := range []struct{ name, rule, want string }{
		{"known_rule", "field_case", "field_case"},
		{"size_rule", "size", "size"},
		{"untrusted_rule", "synthetic-secret", "provider_refusal"},
	} {
		for _, responseError := range []bool{false, true} {
			t.Run(tc.name+map[bool]string{false: "/route", true: "/response"}[responseError], func(t *testing.T) {
				cause := &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "synthetic-secret", Details: map[string]any{"error_kind": "strict_json_upgrade_required", "rule": tc.rule, "path": "synthetic-secret", "token": "synthetic-secret"}}
				router := &executionCredentialTestRouter{err: cause}
				if responseError {
					router.err = nil
					router.response = &plugin.Response{Error: cause}
				}
				binding := plugin.ComponentBinding{Owner: "fixture", TransportKind: "stdio", Capabilities: []plugin.CapabilityDecl{{Name: coreplugin.ExecutionCredentialCapability}}}
				_, err := requestExecutionCredential(context.Background(), router, binding, coreplugin.ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 60})
				var protocol *plugin.ProtocolError
				if !errors.As(err, &protocol) {
					t.Fatalf("untyped refusal: %v", err)
				}
				var output bytes.Buffer
				command := &cobra.Command{}
				command.SetErr(&output)
				_ = renderExecutionCredentialError(command, err)
				var serialized plugin.ProtocolError
				if err := json.Unmarshal(output.Bytes(), &serialized); err != nil {
					t.Fatal(err)
				}
				if serialized.Code != "INVALID_PARAMS" || serialized.Details["error_kind"] != "strict_json_upgrade_required" || serialized.Details["rule"] != tc.want || !strings.Contains(serialized.Message, "strict-json-v1") {
					t.Fatalf("lost upgrade classification: %s", output.String())
				}
				if strings.Contains(output.String(), "synthetic-secret") || len(serialized.Details) != 2 {
					t.Fatalf("provider data leaked: %s", output.String())
				}
			})
		}
	}
}

func TestCredentialConfigStrictClassification(t *testing.T) {
	// Config resolution supplies a wrapped helper error, rather than a provider
	// ProtocolError. It must cross the same redaction boundary without losing kind.
	err := safeExecutionCredentialProviderError(fmt.Errorf("config: %w", &jsonstrict.Error{Rule: "fold_duplicate", Path: "$.synthetic-secret"}), "")
	var protocol *plugin.ProtocolError
	if !errors.As(err, &protocol) {
		t.Fatalf("untyped config refusal: %v", err)
	}
	raw, marshalErr := json.Marshal(protocol)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if protocol.Details["error_kind"] != "strict_json_upgrade_required" || protocol.Details["rule"] != "fold_duplicate" || !strings.Contains(protocol.Message, "strict-json-v1") || strings.Contains(string(raw), "synthetic-secret") {
		t.Fatalf("config refusal lost safe strict classification: %s", raw)
	}
}
