//go:build darwin || linux

package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

func TestDispatchAuthorityRootRefusalDiagnostics(t *testing.T) {
	root, engine, _, a, deps := cliWorkflowFixture(t)
	layout, err := a.RuntimeInputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	journal := admissionstore.New(filepath.Join(root, ".weft", "daemon.db"))
	if _, err := journal.EnrollAdhocAuthority(t.Context(), layout, a.RuntimeInputs, false); err != nil {
		t.Fatal(err)
	}
	recorded, ok, err := journal.RecordedAuthorityRoot(t.Context())
	if err != nil || !ok {
		t.Fatalf("enrollment did not record the root: %v", err)
	}
	wrong := filepath.Join(t.TempDir(), "wrong")
	if err := os.Mkdir(wrong, 0700); err != nil {
		t.Fatal(err)
	}
	a.RuntimeInputs.AuthorityDir = wrong
	installCLIFixtureTool(t, deps)
	cmd := newTasksDispatchCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--prompt", "fixture", "--placement", "adhoc", "--executor", "fixture", "--force", "--root", root})
	err = cmd.ExecuteContext(t.Context())
	var exit *DispatchExitError
	if !errors.As(err, &exit) || exit.Code != 2 || engine.Calls != 0 ||
		!strings.Contains(out.String(), "adhoc_reference_journal_rollback") ||
		!strings.Contains(out.String(), "Set WEFT_ADHOC_AUTHORITY_ROOT to "+recorded) {
		t.Fatalf("missing safe authority-root advice: %v, %s", err, &out)
	}
	t.Log(out.String())
}
