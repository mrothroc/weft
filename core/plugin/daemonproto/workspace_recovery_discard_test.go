package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func validDiscardAudit() WorkspaceRecoveryDiscardAudit {
	return WorkspaceRecoveryDiscardAudit{AuditID: "audit", OperationID: "4f8d7a52-7d2c-4a0e-9b8e-3c1c2b8c9d10", Provider: "weft-local",
		LeaseFingerprint: strings.Repeat("a", 64), LeaseGeneration: "3", Actor: "uid:501", ActorSource: "local_os_project_owner",
		Reason: "exported", RecordedAt: time.Unix(1, 0).UTC(), TaskID: "task", RunID: "run", HoldReason: TmpdirRecoveryHoldReason,
		RuntimeLocator: "/tmp/allocation", Disposition: "operator_discarded", QueueStatus: "failed", TaskEffect: "released"}
}

func TestDecodeWorkspaceRecoveryDiscardHeldParams(t *testing.T) {
	valid := `{"lease_fingerprint":"` + strings.Repeat("a", 64) + `","expected_lease_generation":"3","operation_id":"4f8d7a52-7d2c-4a0e-9b8e-3c1c2b8c9d10","reason":"exported"}`
	if _, err := DecodeWorkspaceRecoveryDiscardHeldParams(json.RawMessage(valid)); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{
		"missing reason":     strings.Replace(valid, `,"reason":"exported"`, ``, 1),
		"blank reason":       strings.Replace(valid, `"exported"`, `"  "`, 1),
		"short fingerprint":  strings.Replace(valid, strings.Repeat("a", 64), "abc", 1),
		"zero generation":    strings.Replace(valid, `"3"`, `"0"`, 1),
		"numeric generation": strings.Replace(valid, `"3"`, `3`, 1),
		"non-uuid operation": strings.Replace(valid, "4f8d7a52-7d2c-4a0e-9b8e-3c1c2b8c9d10", "op", 1),
		"actor smuggled":     strings.Replace(valid, `}`, `,"actor":"root"}`, 1),
		"null member":        strings.Replace(valid, `"exported"`, `null`, 1),
	} {
		if _, err := DecodeWorkspaceRecoveryDiscardHeldParams(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: accepted %s", name, raw)
		}
	}
}

func TestDecodeWorkspaceRecoveryDiscardHeldResult(t *testing.T) {
	encode := func(a WorkspaceRecoveryDiscardAudit) json.RawMessage {
		raw, err := json.Marshal(WorkspaceRecoveryDiscardHeldResult{Audit: a})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if got, err := DecodeWorkspaceRecoveryDiscardHeldResult(encode(validDiscardAudit())); err != nil || got.Audit != validDiscardAudit() {
		t.Fatalf("valid receipt: %+v err=%v", got, err)
	}
	for name, mutate := range map[string]func(*WorkspaceRecoveryDiscardAudit){
		"label actor":         func(a *WorkspaceRecoveryDiscardAudit) { a.Actor = "operator" },
		"other actor source":  func(a *WorkspaceRecoveryDiscardAudit) { a.ActorSource = "authenticated_operator" },
		"other hold reason":   func(a *WorkspaceRecoveryDiscardAudit) { a.HoldReason = "process_recovery_unknown" },
		"relative allocation": func(a *WorkspaceRecoveryDiscardAudit) { a.RuntimeLocator = "allocation" },
		"requeued":            func(a *WorkspaceRecoveryDiscardAudit) { a.QueueStatus = "pending" },
		"other disposition":   func(a *WorkspaceRecoveryDiscardAudit) { a.Disposition = "operator_released" },
		"unknown task effect": func(a *WorkspaceRecoveryDiscardAudit) { a.TaskEffect = "deleted" },
		"zero time":           func(a *WorkspaceRecoveryDiscardAudit) { a.RecordedAt = time.Time{} },
	} {
		a := validDiscardAudit()
		mutate(&a)
		if _, err := DecodeWorkspaceRecoveryDiscardHeldResult(encode(a)); err == nil {
			t.Errorf("%s: accepted receipt", name)
		}
	}
}
