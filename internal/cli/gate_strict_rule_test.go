package cli

import (
	"errors"
	"github.com/spf13/cobra"
	"testing"
	"time"
)

func TestGateEvidenceStrictRule(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.Flags().String("surface", "gates", "")
	cmd.Flags().Duration("timeout", time.Second, "")
	cmd.Flags().String("evidence", "", "")
	cmd.Flags().String("evidence-file", "", "")
	if err := cmd.Flags().Set("evidence", `{"a":1,"A":2}`); err != nil {
		t.Fatal(err)
	}
	err := runGate(cmd, []string{"docs_current"}, newInvocation().inputs)
	var ge *gateCommandError
	if !errors.As(err, &ge) || ge.envelope.Error.Details["error_kind"] != "strict_json_upgrade_required" || ge.envelope.Error.Details["rule"] != "fold_duplicate" {
		t.Fatalf("CLI strict rule: %v", err)
	}
}
