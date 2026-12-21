package cli

import (
	"context"
	"database/sql"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/testutil/recoveryfixture"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type recoveryCommandFixture struct {
	source string
	layout runtimepath.Layout
	host   *adhoclease.Store
	shared *recoveryfixture.Fixture
}

func newRecoveryCommandFixture(t *testing.T) *recoveryCommandFixture {
	t.Helper()
	f := recoveryfixture.New(t, admissionstore.New, openWorkspaceRecoveryAttachment)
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
	cmd, rest, err := workspaceCmd.Find([]string{name})
	if err != nil || cmd == workspaceCmd || len(rest) != 0 {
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
	return recoveryfixture.Call(t, ctx, cmd, func() func() { return newInvocation().bind(rootCmd) }, args...)
}
