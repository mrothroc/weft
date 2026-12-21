package daemonproto

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/reconcile"
)

func TestReconcileRuntimeIdentityAndPresence(t *testing.T) {
	id := reconcile.Identity{Entity: entity.Ref{Kind: "sample", ID: "7"}, Revision: "1", DefinitionSHA256: strings.Repeat("a", 64)}
	params := ReconcileRuntimeParams{Identity: id, ObserveOnly: true}
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	if got, e := DecodeReconcileRuntimeParams(raw); e != nil || got != params {
		t.Fatalf("roundtrip %+v %v", got, e)
	}
	if _, e := DecodeReconcileRuntimeParams([]byte(strings.Replace(string(raw), "true", "false", 1))); e == nil {
		t.Fatal("accepted non-observation")
	}
	r := ReconcileRuntimeResult{Identity: id, ProcessOrigin: "fixed", RuntimeRevision: "r1", Applicability: "none", Runs: []RunExpectation{}}
	decode := func() error {
		raw, e := json.Marshal(r)
		if e != nil {
			t.Fatal(e)
		}
		_, e = DecodeReconcileRuntimeResult(raw, params)
		return e
	}
	if err := decode(); err != nil {
		t.Fatal(err)
	}
	r.Runs = nil
	if decode() == nil {
		t.Fatal("accepted null runs")
	}
	r.Runs = []RunExpectation{{RunID: "run"}}
	r.Applicability, r.Owner, r.Store, r.Subject = "runs", "fixture", "store", "item"
	if decode() == nil {
		t.Fatal("accepted absent lease requirement")
	}
	r.Runs[0].LeaseRequired = new(bool)
	r.Runs = append(r.Runs, r.Runs[0])
	if decode() == nil {
		t.Fatal("accepted repeated run")
	}
	r.Revision = "2"
	var fatal *reconcile.Refusal
	if !errors.As(decode(), &fatal) || fatal.Reason != "snapshot_mismatch" {
		t.Fatal("identity mismatch must invalidate the report")
	}
}
