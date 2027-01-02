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
	delivered := `{` + subject + `,"delivered_commit":"` + strings.Repeat("b", 40) + `"}`
	for _, suffix := range []string{
		`}`,
		`,"prerequisites":null}`,
		`,"prerequisites":[],"extra":1}`,
		`,"prerequisites":[` + entry + `,` + delivered + `]}`,
		`,"prerequisites":[{` + subject + `}]}`,
		`,"prerequisites":[{` + subject + `,"missing":true,"extra":1}]}`,
		`,"prerequisites":[{` + subject + `,"delivered_commit":"HEAD"}]}`,
		`,"prerequisites":[{` + subject + `,"missing":true,"delivered_commit":"` + strings.Repeat("a", 40) + `"}]}`,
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

func TestReconcileIntegrationCommand(t *testing.T) {
	digest := strings.Repeat("a", 64)
	zero := 0
	c := ReconcileCondition{
		Actor:    "actor",
		Origin:   ActionOrigin{Gate: "gate", Binding: &zero, Violation: &zero},
		Edge:     reconcile.Edge{From: "from", To: "to"},
		Identity: reconcile.Identity{Entity: entity.Ref{Kind: "group", ID: "1"}, DefinitionSHA256: digest, Revision: digest},
		Scope:    digest, Evidence: digest, Workflow: digest,
	}
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	subject := `{"kind":"member","id":"2"}`
	entry := `{"subject":{"kind":"member","id":"3"},"delivered_commit":"` + digest + `"}`
	decode := func(proof string) error {
		_, err := DecodeTaskAdhocCommand([]byte(`{"reconcile":` + strings.TrimSuffix(string(raw), "}") + `,"integration":` + proof + `}}`))
		return err
	}
	prefix := `{"subject":` + subject + `,"start_commit":"` + digest + `"`
	for _, list := range []string{"[]", "[" + entry + "]"} {
		if err := decode(prefix + `,"prerequisites":` + list + "}"); err != nil {
			t.Error(err)
		}
	}
	for _, proof := range []string{
		`{"start_commit":"` + digest + `","prerequisites":[]}`,
		prefix + "}", prefix + `,"prerequisites":null}`,
		`{"subject":` + subject + `,"start_commit":"HEAD","prerequisites":[]}`,
		prefix + `,"prerequisites":[` + entry + "," + entry + "]}",
		prefix + `,"prerequisites":[{"subject":` + subject + `,"delivered_commit":"` + digest + `"}]}`,
		prefix + `,"prerequisites":[{"subject":{"kind":"member","id":"3"},"missing":true}]}`,
	} {
		if decode(proof) == nil {
			t.Errorf("accepted %s", proof)
		}
	}
}
