package plugin

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTaskTokenContract(t *testing.T) {
	for _, token := range []string{"abcdefgh", "Ab09._-x", strings.Repeat("a", 8192)} {
		if err := ValidateTaskToken(token, "environment"); err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(token)
		if string(b) != `"`+token+`"` {
			t.Fatal("JSON altered token")
		}
	}
	for _, token := range []string{"", "1234567", strings.Repeat("a", 8193), `abcdefgh"`, `abcdefgh\`, "abcdefgh ", "abcdefgh\n", "abcdefghé", "abcdefgh="} {
		err := ValidateTaskToken(token, "environment")
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.ErrorKind() != "invalid_task_token" || pe.Details["source"] != "environment" {
			t.Fatalf("expected typed value-free refusal: %v", err)
		}
		if token != "" && strings.Contains(err.Error(), token) {
			t.Fatal("token leaked")
		}
	}
	keys := CredentialEnvKeys()
	keys[0] = "mutated"
	if CredentialEnvKeys()[0] == "mutated" {
		t.Fatal("inventory is mutable")
	}
	found := false
	for _, k := range CredentialEnvKeys() {
		found = found || k == TaskTokenEnvKey
	}
	if !found {
		t.Fatal("missing task key")
	}
}

func TestExecutionCredentialCodecs(t *testing.T) {
	req := ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 3600}
	wire, err := EncodeExecutionCredentialRequest(req)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeExecutionCredentialRequest(wire); err != nil || got != req {
		t.Fatalf("request roundtrip: %v", err)
	}
	for _, raw := range []string{`null`, `{}`, `{"version":1,"scope_id":null,"subject_id":"x","ttl_seconds":1}`, `{"version":2,"scope_id":"s","subject_id":"x","ttl_seconds":1}`, `{"version":1,"scope_id":"s","subject_id":"x","ttl_seconds":1,"extra":0}`, string(wire) + ` {}`, `{"version":1,"scope_id":"s","subject_id":"x","ttl_seconds":1.5}`} {
		if _, err := DecodeExecutionCredentialRequest([]byte(raw)); err == nil {
			t.Fatalf("accepted malformed request %s", raw)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	grant := ExecutionCredentialResponse{Version: 1, ScopeID: req.ScopeID, SubjectID: req.SubjectID, ExpiresAt: now.Add(time.Hour), Token: "synthetic-token-123"}
	wire, err = EncodeExecutionCredentialResponse(grant, req, now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeExecutionCredentialResponse(wire, req, now); err != nil || got != grant {
		t.Fatalf("response roundtrip: %v", err)
	}
	generic, _ := json.Marshal(grant)
	if strings.Contains(string(generic), grant.Token) {
		t.Fatal("generic JSON leaked token")
	}
	for _, change := range []func(*ExecutionCredentialResponse){func(g *ExecutionCredentialResponse) { g.ScopeID = "other" }, func(g *ExecutionCredentialResponse) { g.SubjectID = "other" }, func(g *ExecutionCredentialResponse) { g.ExpiresAt = now }, func(g *ExecutionCredentialResponse) { g.Token = `abcdefgh"` }, func(g *ExecutionCredentialResponse) { g.Version = 2 }} {
		bad := grant
		change(&bad)
		if _, err := EncodeExecutionCredentialResponse(bad, req, now); err == nil {
			t.Fatal("accepted invalid grant")
		}
	}
	for _, raw := range []string{`null`, `{}`, strings.Replace(string(wire), `"version":1`, `"version":null`, 1), strings.Replace(string(wire), `"token":"synthetic-token-123"`, `"token":null`, 1), strings.TrimSuffix(string(wire), "}") + `,"extra":0}`, string(wire) + ` []`} {
		if _, err := DecodeExecutionCredentialResponse([]byte(raw), req, now); err == nil {
			t.Fatal("accepted malformed response")
		}
	}
}

func TestExecutionCredentialExpiryPrecision(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	req := ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 3600}
	grant := ExecutionCredentialResponse{Version: 1, ScopeID: "scope", SubjectID: "subject", ExpiresAt: now.Add(1500 * time.Millisecond), Token: "synthetic-task-token-123"}
	wire, err := EncodeExecutionCredentialResponse(grant, req, now)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeExecutionCredentialResponse(wire, req, now)
	if err != nil || decoded != grant {
		t.Fatal("RFC3339 fractional expiry was lost")
	}
	for _, invalid := range []string{`synthetic"token`, `synthetic\token`} {
		raw, err := json.Marshal(map[string]any{"version": 1, "scope_id": "scope", "subject_id": "subject", "expires_at": now.Add(time.Hour).Format(time.RFC3339), "token": invalid})
		if err != nil {
			t.Fatal(err)
		}
		_, err = DecodeExecutionCredentialResponse(raw, req, now)
		var pe *ProtocolError
		if !errors.As(err, &pe) || pe.Code != "INVALID_PARAMS" || pe.ErrorKind() != "invalid_task_token" || pe.Details["source"] != "issuance_response" {
			t.Fatal("missing typed response token refusal")
		}
		output, _ := json.Marshal(pe)
		if strings.Contains(string(output), invalid) {
			t.Fatal("invalid value echoed")
		}
	}
}

func TestExecutionCredentialExpiryFixedWidth(t *testing.T) {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	req := ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 3600}
	for _, tc := range []struct {
		name        string
		nanoseconds int
		want        string
	}{
		{"whole_second", 0, "2030-01-01T00:00:01.000000000Z"},
		{"trailing_zeroes", 500000000, "2030-01-01T00:00:01.500000000Z"},
		{"nanosecond_precision", 123456789, "2030-01-01T00:00:01.123456789Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			expiry := now.Add(time.Second + time.Duration(tc.nanoseconds))
			grant := ExecutionCredentialResponse{Version: 1, ScopeID: req.ScopeID, SubjectID: req.SubjectID, ExpiresAt: expiry, Token: "synthetic-token-123"}
			raw, err := EncodeExecutionCredentialResponse(grant, req, now)
			if err != nil {
				t.Fatal(err)
			}
			var wire executionCredentialWire
			if err := json.Unmarshal(raw, &wire); err != nil {
				t.Fatal(err)
			}
			if wire.ExpiresAt != tc.want {
				t.Fatalf("wire expires_at = %q, want %q", wire.ExpiresAt, tc.want)
			}
			decoded, err := DecodeExecutionCredentialResponse(raw, req, now)
			if err != nil {
				t.Fatal(err)
			}
			if !decoded.ExpiresAt.Equal(expiry) {
				t.Fatal("round trip changed expiry instant")
			}
		})
	}
}

func TestExecutionCredentialExpiryComparisonUsesInstant(t *testing.T) {
	req := ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 3600}
	for _, tc := range []struct {
		forms   []string
		instant time.Time
	}{
		{[]string{"2030-01-01T00:00:01Z", "2030-01-01T00:00:01.000000000Z"}, time.Date(2030, 1, 1, 0, 0, 1, 0, time.UTC)},
		{[]string{"2030-01-01T00:00:01.5Z", "2030-01-01T00:00:01.500Z", "2030-01-01T00:00:01.500000000Z"}, time.Date(2030, 1, 1, 0, 0, 1, 500000000, time.UTC)},
	} {
		for _, form := range tc.forms {
			t.Run(form, func(t *testing.T) {
				raw, err := json.Marshal(executionCredentialWire{1, req.ScopeID, req.SubjectID, form, "synthetic-token-123"})
				if err != nil {
					t.Fatal(err)
				}
				for _, offset := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
					decoded, err := DecodeExecutionCredentialResponse(raw, req, tc.instant.Add(offset))
					if offset < 0 {
						if err != nil {
							t.Fatalf("future instant rejected: %v", err)
						}
						if !decoded.ExpiresAt.Equal(tc.instant) {
							t.Fatal("equivalent encoding changed expiry instant")
						}
					} else if err == nil {
						t.Fatal("accepted expiry at or before now")
					}
				}
			})
		}
	}
	for _, form := range []string{"2030-01-01T00:00:01+00:00", "2030-01-01T00:00:01", "not-a-timeZ"} {
		raw, err := json.Marshal(executionCredentialWire{1, req.ScopeID, req.SubjectID, form, "synthetic-token-123"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeExecutionCredentialResponse(raw, req, time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)); err == nil {
			t.Fatalf("accepted non-UTC-Z or malformed expiry %q", form)
		}
	}
}
