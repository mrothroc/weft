package sqlite

import (
	"errors"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestLegacyEvidenceClassificationStrict(t *testing.T) {
	for _, raw := range []string{`{"kind":"x","Kind":""}`, `{"Kind":""}`, `{"kind":null}`, `{"kind":1}`, `null`, `{`, `{"nested":{"a":1,"A":2}}`} {
		if _, err := legacyDesignEvidence(raw); err == nil {
			t.Fatalf("invalid evidence eligible: %s", raw)
		}
	}
	for _, c := range []struct {
		raw    string
		legacy bool
	}{{"", true}, {`{}`, true}, {`{"kind":""}`, true}, {`{"kind":"design_structural_review"}`, false}, {`{"kind":"other"}`, false}} {
		got, err := legacyDesignEvidence(c.raw)
		if err != nil || got != c.legacy {
			t.Fatalf("%s: %v %v", c.raw, got, err)
		}
	}
}
func TestStructuralSelectorValidatesCompleteReceipt(t *testing.T) {
	for _, raw := range []string{`{"kind":"design_structural_review","version":1}`, `{"kind":"design_structural_review","Kind":"other"}`, `{"Kind":"design_structural_review"}`} {
		t.Run(raw, func(t *testing.T) {
			s := newTestStore(t)
			design, receipt := attestationArtifacts(t, s)
			if _, err := s.DB().Exec("UPDATE review_results SET evidence_json=? WHERE id=?", raw, receipt.ID); err != nil {
				t.Fatal(err)
			}
			revision := attestationStorageInput(design, receipt, "id", model.DesignAttestationApproved).DesignRevision
			check := func(reader storage.DesignAttestationContextReader) {
				_, err := reader.GetLatestStructuralDesignReview(t.Context(), design.ID, revision)
				var invalid *pluginreview.DesignEvidenceError
				if !errors.As(err, &invalid) || errors.Is(err, model.ErrNotFound) {
					t.Fatalf("invalid candidate became missing/selected: %v", err)
				}
			}
			check(s)
			if err := s.WithDesignAttestationTx(t.Context(), func(tx storage.Store) error { check(tx.(storage.DesignAttestationContextReader)); return nil }); err != nil {
				t.Fatal(err)
			}
		})
	}
}
