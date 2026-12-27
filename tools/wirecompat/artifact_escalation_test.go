package wirecompat

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func TestArtifactEscalationPeerMatrix(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	raw := goOutput(t, root, filepath.Join(root, "go.work"), "run", "-mod=readonly", "./tools/wirecompat/testdata/current.go", "artifact")
	var pair struct {
		Contract, Selected, Plain, Question json.RawMessage
		Request                             daemonproto.AdhocEffectParams
	}
	if err = json.Unmarshal(raw, &pair); err != nil {
		t.Fatal(err)
	}
	c, err := daemonproto.DecodeArtifactHookContract(pair.Contract)
	if err != nil || len(c.Extensions) != 1 || c.Extensions[0] != "adhoc-artifact-escalation-v1" {
		t.Fatalf("advertisement: %v", err)
	}
	cmd, err := daemonproto.DecodeTaskAdhocCommand(pair.Request.Operation.Command)
	if err != nil || cmd.Artifact == nil || cmd.Artifact.Phase != "publish" {
		t.Fatalf("legacy publish: %v", err)
	}
	got, err := daemonproto.DecodeAdhocEffectResult(pair.Plain, pair.Request)
	if err != nil || got.Receipt.Phase != "refused" || got.Receipt.Event != nil || got.Receipt.ArtifactReason != "ARTIFACT_HOOK_FAILED" {
		t.Fatalf("legacy refusal: %v", err)
	}
	if _, err = daemonproto.DecodeAdhocEffectResult(pair.Question, pair.Request); err == nil {
		t.Fatal("old reader accepted unsolicited question")
	}
	var detail *jsonstrict.Error
	if err = decode(command, pair.Selected); !errors.As(err, &detail) || detail.Rule != "unknown_field" || detail.Path != "$.artifact_escalation_version" {
		t.Fatalf("misrouted selected command: %v", err)
	}
}
