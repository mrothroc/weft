package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/quest/migrate"
)

func TestProjectStoreTeardownReplyRendersRecoveryPaths(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		name := "text"
		if asJSON {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			expected := migrate.NewProjectStoreResult(t.TempDir(), false)
			cutover := expected
			cutover.Status = "incomplete"
			cutover.BackupDB = expected.SourceDB + ".backup"
			cutover.ArchiveDir = expected.SourceDB + ".archive"
			cutover.StagingDir = expected.SourceDB + ".staging"
			cutover.Error = &migrate.ProjectStoreError{Kind: "publish_durability_uncertain", Message: "publish sync failed", NextAction: "Keep the recovery files."}
			reply := projectStoreMigrationReply(expected, nil, &plugin.ProtocolError{
				Code: "INTERNAL_ERROR", Message: "teardown failed",
				Details: map[string]any{
					"error_kind":                     migrate.ProjectStoreFinishErrorKind,
					migrate.ProjectStoreResultDetail: cutover,
				},
			})
			var stdout, stderr bytes.Buffer
			cmd := &cobra.Command{}
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			err := renderProjectStoreMigration(cmd, reply, asJSON)
			var exit projectStoreExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(err.Error(), "teardown failed") ||
				!strings.Contains(err.Error(), "publish sync failed") {
				t.Fatalf("lost cutover or teardown failure: %v", err)
			}
			output := stderr.String()
			if asJSON {
				output = stdout.String()
			}
			for _, path := range []string{cutover.BackupDB, cutover.ArchiveDir, cutover.StagingDir} {
				if !strings.Contains(output, path) {
					t.Errorf("recovery path %q missing from %s", path, output)
				}
			}
		})
	}
}
