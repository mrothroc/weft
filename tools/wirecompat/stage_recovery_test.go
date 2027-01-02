package wirecompat

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/jsonstrict"
)

func TestStageRecoveryPeerMatrix(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	raw := goOutput(t, root, filepath.Join(root, "go.work"), "run", "-mod=readonly", "./tools/wirecompat/testdata/current.go", "stage-recovery")
	var pair struct{ Plain, Selected json.RawMessage }
	if err = json.Unmarshal(raw, &pair); err != nil {
		t.Fatal(err)
	}
	if err = decode(command, pair.Plain); err != nil {
		t.Fatalf("legacy failure: %v", err)
	}
	var detail *jsonstrict.Error
	if err = decode(command, pair.Selected); !errors.As(err, &detail) || detail.Rule != "unknown_field" || detail.Path != "$.stage_crash" {
		t.Fatalf("misrouted crash evidence: %v", err)
	}
}
