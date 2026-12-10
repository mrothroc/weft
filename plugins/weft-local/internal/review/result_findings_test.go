package review_test

import (
	"encoding/json"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

func TestReviewResultFindingsEveryPath(t *testing.T) {
	for _, tc := range []struct {
		name     string
		raw      string
		fromCore bool
	}{
		{"literal", "", false},
		{"decoded_missing", `{}`, false},
		{"decoded_null", `{"findings":null}`, false},
		{"decoded_empty", `{"findings":[]}`, false},
		{"decoded_nonempty", `{"findings":[{"severity":"LOW","category":"Quality","message":"note"}]}`, false},
		{"from_core_missing", `{}`, true},
		{"from_core_null", `{"findings":null}`, true},
		{"from_core_empty", `{"findings":[]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var result review.ReviewResult
			if tc.fromCore {
				var err error
				result, err = review.FromCoreResult(coreresult.Result{Details: json.RawMessage(tc.raw)})
				if err != nil {
					t.Fatal(err)
				}
				if result.Findings == nil {
					t.Error("FromCoreResult must initialize its findings slice")
				}
			} else if tc.raw != "" {
				if err := json.Unmarshal([]byte(tc.raw), &result); err != nil {
					t.Fatal(err)
				}
			}
			// Exercise both a value copy and pointer marshaling. Raw decoding
			// retains its normal missing/null semantics until serialization.
			copied := result
			for _, value := range []any{copied, &copied} {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				assertReviewFindingsArray(t, raw, len(result.Findings))
			}
			core, err := review.ToCoreResult(result, "review")
			if err != nil {
				t.Fatal(err)
			}
			assertReviewFindingsArray(t, core.Details, len(result.Findings))
		})
	}
}

func assertReviewFindingsArray(t *testing.T, raw []byte, count int) {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	findings, ok := object["findings"].([]any)
	if !ok || len(findings) != count {
		t.Errorf("findings must serialize as an array of %d items: %s", count, raw)
	}
}

func TestReviewResultMarshalDoesNotMutateFindings(t *testing.T) {
	result := review.ReviewResult{}
	if _, err := json.Marshal(&result); err != nil {
		t.Fatal(err)
	}
	if result.Findings != nil {
		t.Error("marshaling must not mutate the caller's findings slice")
	}
}
