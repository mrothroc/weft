package taskschema

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/sdlc-contract/toolvocab"
)

func TestSupportedUpdateFieldsParity(t *testing.T) {
	fields := map[string][]string{"update": SingleTaskUpdateFieldNames(), "batch": BatchUpdateFieldNames()}
	if err := toolvocab.CheckUpdateFields(toolvocab.Local, fields); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("TASK_UPDATE_INVENTORY %s", raw)
}

// TestUpdateFieldsDSLDescriptionMentionsEveryKey binds the gomcp DSL
// Description string to the single source: every advertised key must
// appear in the rendered description.
func TestUpdateFieldsDSLDescriptionMentionsEveryKey(t *testing.T) {
	desc := UpdateFieldsDSLDescription()
	for _, n := range SingleTaskUpdateFieldNames() {
		if !strings.Contains(desc, n) {
			t.Errorf("DSL description missing single-task key %q:\n%s", n, desc)
		}
	}
	for _, n := range BatchUpdateFieldNames() {
		if !strings.Contains(desc, n) {
			t.Errorf("DSL description missing batch key %q:\n%s", n, desc)
		}
	}
}
