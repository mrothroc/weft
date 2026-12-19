package daemonproto

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

func TestStageOverrideNegotiation(t *testing.T) {
	if raw := StageOverrideProbe(nil); raw != nil {
		t.Fatalf("legacy probe %s", raw)
	}
	w := &executor.WorkflowSpec{StageOverrides: process.StageOverrides{"write": {Options: map[string]string{"effort": "high"}}}}
	v, err := DecodeStageOverrideProbe(StageOverrideProbe(w))
	if err != nil || v != 1 {
		t.Fatalf("probe: %d %v", v, err)
	}
	for _, raw := range []string{`{"stage_overrides_version":2}`, `{"stage_overrides_version":null}`, `{"Stage_overrides_version":1}`} {
		if _, err := DecodeStageOverrideProbe(json.RawMessage(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	const base = `{"version":1,"run_binding":true,"pool_admission":true`
	for _, tc := range []struct {
		tail string
		want int
	}{{"}", 0}, {`,"stage_overrides_version":1}`, 1}} {
		result, err := DecodeRunContractResult(json.RawMessage(base + tc.tail))
		if err != nil || result.StageOverridesVersion != tc.want {
			t.Errorf("acknowledgement: %+v %v", result, err)
		}
	}
	if _, err := DecodeRunContractResult(json.RawMessage(base + `,"stage_overrides_version":2}`)); err == nil {
		t.Error("accepted unsupported acknowledgement")
	}
}

func TestStageOverrideWireRefusesMalformedChoices(t *testing.T) {
	for _, raw := range []string{
		`{"stage_overrides":null}`,
		`{"stage_overrides":{}}`,
		`{"Stage_Overrides":{"x":{"engine":"other"}}}`,
		`{"stage_overrides":{"x":{"engine":"a","engine":"b"}}}`,
		`{"stage_overrides":{"x":{"Engine":"a"}}}`,
		`{"stage_overrides":{"x":{"states":[]}}}`,
		`{"stage_overrides":{"x":{"model":null}}}`,
		`{"stage_overrides":{"x":{"options":{"effort":null}}}}`,
		`{"stage_overrides":{"x":{"options":{"effort":1}}}}`,
	} {
		var w executor.WorkflowSpec
		if err := json.Unmarshal([]byte(raw), &w); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
