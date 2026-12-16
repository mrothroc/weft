package weftlocal_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestCodeAttestParamsHaveNoTrustLabel(t *testing.T) {
	p, _, _, project, release := scopedFixture(t)
	req := map[string]string{"action": "attest", "project_id": project, "release_id": release, "input_id": "i", "reviewer_id": "reader", "reviewer_kind": "human", "disposition": "approved", "summary": "Checked all files"}
	for _, tc := range []struct{ field, code, want string }{
		{"", "NOT_FOUND", "no_pending_attestation"},
		{"trust_kind", "INVALID_PARAMS", "trust_kind"},
	} {
		if tc.field != "" {
			req[tc.field] = "deterministic"
		}
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.HandleRequest(scopedReviewContext(t), "code", raw)
		var refusal *weftlocal.ProtocolError
		if !errors.As(err, &refusal) || refusal.Code != tc.code || !strings.Contains(refusal.Message, tc.want) {
			t.Errorf("want %s mentioning %s, got %v", tc.code, tc.want, err)
		}
	}
}
