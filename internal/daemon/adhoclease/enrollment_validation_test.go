package adhoclease_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func TestAdhocReferenceEnrollmentRejectsMalformedResume(t *testing.T) {
	for _, field := range []string{"nonce", "from_schema", "to_schema", "operator_id", "enrolled_at"} {
		t.Run(field, func(t *testing.T) {
			f := newUnopenedFixture(t, true)
			// A durable but incomplete cutover may be resumed only from its exact
			// bounded, canonical enrollment capability, never caller-selected paths.
			var issuer, attachment string
			if err := f.db.QueryRow(`SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&issuer); err != nil {
				t.Fatal(err)
			}
			var err error
			attachment, err = adhoclease.AttachmentDigest(f.config.Path, issuer)
			if err != nil {
				t.Fatal(err)
			}
			record := map[string]any{"version": 1, "kind": "legacy_origin_enrollment", "issuer_id": issuer, "attachment_digest": attachment, "nonce": strings.Repeat("A", 43), "from_schema": "2", "to_schema": "3", "operator_id": "0", "enrolled_at": "2026-10-28T00:00:00Z", "drain_policy_version": 1, "grants_retired": true, "bindings_closed": true, "operations_resolved": true, "processes_drained": true}
			bad := map[string]string{"nonce": "../" + strings.Repeat("A", 40), "from_schema": "1", "to_schema": "0", "operator_id": "-1", "enrolled_at": "0001-01-01T00:00:00Z"}
			record[field] = bad[field]
			raw, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.db.Exec(`INSERT INTO _dispatch_admission_meta VALUES('adhoc_enrollment',?)`, raw); err != nil {
				t.Fatal(err)
			}
			store, err := adhoclease.Open(t.Context(), f.config)
			if store != nil {
				if closeErr := store.Close(); closeErr != nil {
					t.Error(closeErr)
				}
			}
			if err == nil {
				t.Fatal("malformed enrollment resumed")
			}
			if _, err := os.Stat(f.config.IssuerDirectory); !os.IsNotExist(err) {
				t.Fatalf("malformed enrollment allocated external authority state: %v", err)
			}

		})
	}
}
