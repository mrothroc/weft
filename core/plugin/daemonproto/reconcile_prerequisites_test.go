package daemonproto

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/core/entity"
	"wefthq.dev/weft/core/reconcile"
)

func TestReconcilePrerequisitesStrictEvidence(t *testing.T) {
	p := ReconcilePrerequisitesParams{Identity: reconcile.Identity{Entity: entity.Ref{Kind: "group", ID: "1"}, DefinitionSHA256: strings.Repeat("a", 64), Revision: "current"}, Subject: entity.Ref{Kind: "member", ID: "2"}, ObserveOnly: true}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := DecodeReconcilePrerequisitesParams(raw); err != nil || got != p {
		t.Fatal(got, err)
	}
	prefix := strings.TrimSuffix(string(raw), "}")
	if _, err := DecodeReconcilePrerequisitesParams([]byte(prefix + `,"extra":1}`)); err == nil {
		t.Fatal("accepted unknown parameter")
	}
	subject := `"subject":{"kind":"member","id":"3"}`
	entry := `{` + subject + `,"missing":true}`
	delivered := `{` + subject + `,"commit":"` + strings.Repeat("b", 40) + `"}`
	for _, suffix := range []string{
		`}`,
		`,"prerequisites":null}`,
		`,"prerequisites":[],"extra":1}`,
		`,"prerequisites":[` + entry + `,` + delivered + `]}`,
		`,"prerequisites":[{` + subject + `}]}`,
		`,"prerequisites":[{` + subject + `,"missing":true,"extra":1}]}`,
		`,"prerequisites":[{` + subject + `,"commit":"HEAD"}]}`,
		`,"prerequisites":[{` + subject + `,"missing":true,"commit":"` + strings.Repeat("a", 40) + `"}]}`,
	} {
		if _, err := DecodeReconcilePrerequisitesResult([]byte(prefix+suffix), p); err == nil {
			t.Fatalf("accepted %s", suffix)
		}
	}
	for _, list := range []string{"[]", "[" + entry + "]", "[" + delivered + "]"} {
		got, err := DecodeReconcilePrerequisitesResult([]byte(prefix+`,"prerequisites":`+list+"}"), p)
		if err != nil || got.Prerequisites == nil {
			t.Fatal(got, err)
		}
	}
}
