package reviewadapter_test

import (
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/jsonstrict"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/reviewadapter"
)

func TestStrictScopeClassification(t *testing.T) {
	for _, raw := range []string{`{"Review_Scope":"structural","disposition":"APPROVED"}`, `{"review_scope":"other","Review_Scope":"structural","disposition":"APPROVED"}`} {
		_, _, err := reviewadapter.GateResultFromCoreResult("other_review", &coreresult.Result{Details: json.RawMessage(raw)})
		var strict *jsonstrict.Error
		if !errors.As(err, &strict) {
			t.Fatalf("scope classification must refuse before generic approval: %v", err)
		}
	}
}
