package poolcoordproto

import (
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
)

func TestPoolCoordContractStrict(t *testing.T) {
	scope := PoolScope{ProjectRoot: "/project", Provider: "provider", ProviderNamespace: "namespace", StoreID: "store", AuthorityID: "issuer", AuthorityEpoch: 1}
	ref := PoolOperationRef{
		Version: Version, Scope: scope, TaskRef: "task", TaskRevision: timefmt.Format(time.Unix(1, 0)),
		OccurrenceKey: "occurrence", ProviderAdmissionKey: "admission", RowKey: "row",
		Run:         executor.RunAdmission{RunID: "run", Placement: "pool", DispatchedAt: time.Unix(1, 0).UTC()},
		Grant:       &PoolGrantRef{Attempt: 1, Generation: 1, ExecutionID: "execution", WorkerID: "worker", SessionInstance: "session", GrantFingerprint: strings.Repeat("1", 64)},
		OperationID: "operation", Slot: "lock", Kind: KindLock,
	}
	command := PoolCommand{Ref: ref, Lock: &LockCommand{}}
	var err error
	command.Ref.Digest, err = CommandDigest(command)
	if err != nil {
		t.Fatal(err)
	}
	ref = command.Ref
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	witness, err := Sign(key, "key", MethodPoolTaskApply, ref, strings.Repeat("2", 64), timefmt.Format(time.Unix(2, 0)))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(PoolApplyRequest{Command: command, Witness: witness})
	if err != nil {
		t.Fatal(err)
	}
	t.Run("decode", func(t *testing.T) {
		if _, err := DecodeApply(raw); err != nil {
			t.Fatal(err)
		}
		for name, malformed := range map[string]string{
			"duplicate":       strings.Replace(string(raw), `"attempt":1`, `"attempt":1,"attempt":1`, 1),
			"field case":      strings.Replace(string(raw), `"attempt":1`, `"Attempt":1`, 1),
			"missing":         strings.Replace(string(raw), `"attempt":1,`, "", 1),
			"null arm":        strings.Replace(string(raw), `"lock":{}`, `"lock":{},"ack":null`, 1),
			"wrong arm":       strings.Replace(string(raw), `"lock":{}`, `"ack":{}`, 1),
			"zero generation": strings.Replace(string(raw), `"generation":1`, `"generation":0`, 1),
			"wrong slot":      strings.Replace(string(raw), `"slot":"lock"`, `"slot":"terminal"`, 1),
			"digest conflict": strings.Replace(string(raw), `"task_ref":"task"`, `"task_ref":"different"`, 1),
			"trailing":        string(raw) + " {}",
		} {
			t.Run(name, func(t *testing.T) {
				if _, err := DecodeApply([]byte(malformed)); err == nil {
					t.Fatal("malformed apply accepted")
				}
			})
		}
	})
	t.Run("witness", func(t *testing.T) {
		if err := Verify(pub, "key", MethodPoolTaskApply, scope, ref, witness); err != nil {
			t.Fatal(err)
		}
		otherScope := scope
		otherScope.StoreID = "different"
		if Verify(pub, "key", MethodPoolTaskApply, otherScope, ref, witness) == nil {
			t.Error("cross-scope witness accepted")
		}
		if Verify(pub, "key", MethodPoolTaskCancel, scope, ref, witness) == nil {
			t.Error("cross-verb witness accepted")
		}
		forged := witness
		forged.CoreDigest = strings.Repeat("3", 64)
		if Verify(pub, "key", MethodPoolTaskApply, scope, ref, forged) == nil {
			t.Error("forged witness accepted")
		}
	})
	t.Run("receipt echo", func(t *testing.T) {
		receipt := PoolReceipt{Ref: ref, Disposition: Cancelled}
		raw, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := DecodeReceipt(raw, ref, MethodPoolTaskCancel); err != nil {
			t.Fatal(err)
		}
		ref.OperationID = "different"
		if _, err := DecodeReceipt(raw, ref, MethodPoolTaskCancel); err == nil {
			t.Fatal("receipt with different operation ID accepted")
		}
	})
}
