package designapproval_test

import (
	"strings"
	"testing"
	approval "wefthq.dev/weft/plugins/weft-local/internal/designapproval"
)

func TestPersistedAttestationConflictingEvidence(t *testing.T) {
	for _, pair := range [][2]string{{`"content_evaluated":false`, `"content_evaluated":true,"Content_Evaluated":false`}, {`"status_transition":null`, `"status_transition":"approved","Status_Transition":null`}, {`"content_evaluated":false`, `"Content_Evaluated":false`}, {`"status_transition":null`, `"Status_Transition":null`}} {
		t.Run(pair[1], func(t *testing.T) {
			s := approvalStore(t)
			design, a := persistedAttestationFacts(t, s)
			var raw string
			if err := s.DB().QueryRow("SELECT evidence_json FROM review_results WHERE id=?", a.StructuralReviewID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			raw = strings.Replace(raw, pair[0], pair[1], 1)
			if _, err := s.DB().Exec("UPDATE review_results SET evidence_json=? WHERE id=?", raw, a.StructuralReviewID); err != nil {
				t.Fatal(err)
			}
			got, err := approval.ResolveCurrent(t.Context(), approval.PortsFromStore(s), design.TaskID)
			if err == nil && got.ApprovalValid {
				t.Fatal("conflicting persisted receipt authorized work")
			}
		})
	}
}
