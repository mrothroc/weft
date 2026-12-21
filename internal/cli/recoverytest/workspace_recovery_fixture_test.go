package recoverytest

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/cli/internal/testaccess"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/recoveryfixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type workspaceRecoveryEntry = cli.RecoveryEntryForTest
type workspaceRecoveryHold = cli.RecoveryHoldForTest

type recoveryCommandFixture struct {
	source string
	layout runtimepath.Layout
	host   *adhoclease.Store
	shared *recoveryfixture.Fixture
}

func newRecoveryCommandFixture(t *testing.T) *recoveryCommandFixture {
	t.Helper()
	f := recoveryfixture.New(t, admissionstore.New, cli.OpenRecoveryForTest(testaccess.New()))
	return &recoveryCommandFixture{source: f.Source, layout: f.Layout, host: f.Host, shared: f}
}

func (f *recoveryCommandFixture) workspace(t *testing.T, name, fault string) (executor.WorktreeRecord, string) {
	t.Helper()
	return f.shared.Workspace(t, name, fault)
}

func (f *recoveryCommandFixture) settledBindingDB(t *testing.T) *sql.DB {
	t.Helper()
	return f.shared.SettledBindingDB(t)
}

func recoveryCommand(t *testing.T, name string) *cobra.Command {
	t.Helper()
	cmd, rest, parent, err := cli.RecoveryForTest(testaccess.New(), name)
	if err != nil || parent || len(rest) != 0 {
		t.Fatalf("AC6 workspace %s command is unavailable: %v", name, err)
	}
	return cmd
}

func callRecoveryCommand(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	return callRecoveryCommandContext(t, context.Background(), cmd, args...)
}

func callRecoveryCommandContext(t *testing.T, ctx context.Context, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	return recoveryfixture.Call(t, ctx, cmd, func() func() { return cli.BindRecoveryForTest(testaccess.New()) }, args...)
}

// Optional fixture artifacts go only to an explicitly selected private temp
// directory. The supervising test runner copies them after the suite exits.
func saveRecoveryExample(t *testing.T, name, text string) {
	t.Helper()
	dir := os.Getenv("GO_WEFT_RECOVERY_TEST_EXAMPLES")
	if dir == "" {
		return
	}
	base, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(base, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.Base(name) != name {
		t.Fatal("example export must be a private temp descendant")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	file, err := root.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
