package daemonproto

import (
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/jsonstrict"
)

func TestRunContractAuthorizationUsesExactKeys(t *testing.T) {
	for _, raw := range []string{
		`{"version":1,"pool_admission":true,"run_binding":true,"pool_admission_dedup":false,"POOL_ADMISSION_DEDUP":"same-key-same-digest-retained-v1","dedup_namespace_id":"ledger"}`,
		`{"version":1,"pool_admission":true,"run_binding":true,"Pool_Admission_Dedup":"same-key-same-digest-retained-v1","dedup_namespace_id":"ledger"}`,
	} {
		got, e := DecodeRunContractResult(json.RawMessage(raw))
		var strict *jsonstrict.Error
		if !errors.As(e, &strict) || got.PoolAdmissionDedup != "" {
			t.Fatalf("alias authorized resend: %+v %v", got, e)
		}
	}
	for _, raw := range []string{
		`{"VERSION":1,"pool_admission":true,"run_binding":true}`,
		`{"version":1,"POOL_ADMISSION":true,"run_binding":true}`,
		`{"version":1,"pool_admission":true,"RUN_BINDING":true}`,
		`{"version":1,"pool_admission":true,"run_binding":true,"pool_admission_dedup":"same-key-same-digest-retained-v1","DEDUP_NAMESPACE_ID":"ledger"}`,
	} {
		if got, e := DecodeRunContractResult(json.RawMessage(raw)); !errors.As(e, new(*jsonstrict.Error)) {
			t.Fatalf("authorization alias accepted: %+v", got)
		}
	}
	raw := json.RawMessage(`{"version":1,"pool_admission":true,"run_binding":true,"pool_admission_dedup":"same-key-same-digest-retained-v1","dedup_namespace_id":"right","DEDUP_NAMESPACE_ID":"wrong"}`)
	got, e := DecodeRunContractResult(raw)
	if !errors.As(e, new(*jsonstrict.Error)) {
		t.Fatal(got, e)
	}
	// An explicit false remains valid but never attests, without any aliases.
	got, e = DecodeRunContractResult([]byte(`{"version":1,"pool_admission":true,"run_binding":true,"pool_admission_dedup":false}`))
	if e != nil || got.PoolAdmissionDedup != "" {
		t.Fatalf("false attested: %+v %v", got, e)
	}
}
