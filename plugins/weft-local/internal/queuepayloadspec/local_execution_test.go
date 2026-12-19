package queuepayloadspec

import (
	"encoding/json"
	"testing"
)

func TestLocalExecutionRequiresCompleteQueueEnvelope(t *testing.T) {
	for _, request := range []string{
		`{"contract":{"execution_settings_version":2}}`,
		`{"contract":{"execution_settings_version":2},"workflow":{"process_name":"fallback","stage_overrides":{"work":{"engine":"other"}}}}`,
		`{"contract":{"execution_settings_version":2},"workflow":{"process_yaml":"process: {name: sample}\ninitial: work\nstates: [{name: work, executor_action: compose}]\n","stage_overrides":{"missing":{"engine":"other"}}}}`,
	} {
		raw := json.RawMessage(`{"required_engine":"base",` + request[1:])
		if _, err := DecodeValidated(raw); err == nil {
			t.Errorf("accepted incomplete or stale queue request %s", raw)
		}
	}
}
