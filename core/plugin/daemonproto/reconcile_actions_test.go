package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/reconcile"
	"wefthq.dev/weft/core/result"
)

func TestReconcileActionsRequireExactOwnerDeclaration(t *testing.T) {
	digest := strings.Repeat("a", 64)
	id := reconcile.Identity{Entity: entity.Ref{Kind: "group", ID: "one"}, Revision: "v", DefinitionSHA256: digest}
	p := ReconcileActionsParams{Identity: id, ObserveOnly: true, Target: "next", Next: &reconcile.Edge{From: "now", To: "next"}}
	d := SubjectDecision{Subject: entity.Ref{Kind: "member", ID: "two"}, Kind: reconcile.Dispatch, Authority: result.AuthorityAgent, Workflow: digest, ProcessName: "flow", Evidence: digest}
	r := ReconcileActionsResult{ReconcileActionsParams: p, Scope: digest, Shared: digest, Actor: "principal", Origin: &ActionOrigin{Gate: "check", Binding: new(int), Violation: new(int)}, Members: []SubjectDecision{d}}
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = DecodeReconcileActionsResult(raw, p); err != nil {
		t.Fatal(err)
	}
	for _, change := range [][2]string{
		{`"authority":"agent"`, `"authority":"operator"`},
		{`"binding_index":0`, `"binding_index":null`},
		{`"revision":"v"`, `"revision":"stale"`},
		{`"observe_only":true`, `"observe_only":false`},
		{`"kind":"dispatch"`, `"kind":"dispatch","command":"run"`},
	} {
		bad := strings.Replace(string(raw), change[0], change[1], 1)
		if _, err = DecodeReconcileActionsResult([]byte(bad), p); err == nil {
			t.Fatalf("accepted change %v in %s", change, bad)
		}
	}
}
