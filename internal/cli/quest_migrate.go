package cli

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/storepaths"
)

func init() {
	rootCmd.AddCommand(questMigrateCmd)
	questMigrateCmd.Flags().Bool("project-store", false, "resolve the legacy project store")
	questMigrateCmd.Flags().Bool("dry-run", false, "compare both project stores without changing database files")
	questMigrateCmd.Flags().Bool("json", false, "emit a single project-store result")

	questMigrateCmd.Flags().Bool("archive-legacy", false, "archive the legacy store while keeping the canonical store")
	questMigrateCmd.Flags().String("confirm-preview", "", "confirmation ID from the project-store dry run")

	questMigrateCmd.Flags().String("source", "", "path to the legacy weft-local store (default <root>/.weft/weft.db)")
	questMigrateCmd.Flags().String("quest-db", "", "path to the destination core quest store (default <root>/.weft/quest.db)")
	questMigrateCmd.Flags().String("backup", "", "path for the source backup snapshot (default <source>.cutover-backup-<timestamp>)")
	questMigrateCmd.Flags().String("report", "", "path for the orphan report (default <root>/.weft/quest-cutover-report.json)")
}

// questMigrateCmd is a top-level, self-contained command (in skipAppInit) that
// operates directly on SQLite files. It deliberately does NOT hang off the
// plugin-proxy `quest` parent: that parent is served by the weft-local plugin,
// and attaching to it would force a full plugin/app boot — the exact SDLC
// materialization this release moves quest away from. As a top-level command in
// skipAppInit it needs no App or plugin transport.
var questMigrateCmd = &cobra.Command{
	Use:   "quest-migrate",
	Short: "One-shot cutover of quest data from the legacy store into .weft/quest.db",
	Long: `Copy quest data (quests, strands, quest_journal) out of the legacy
weft-local store (.weft/weft.db) into the core-owned quest store (.weft/quest.db).

The source database is backed up first (VACUUM INTO snapshot) and is only read,
never modified. Rows are copied preserving their ids and timestamps. FK-orphan
rows (a row whose referenced parent is missing) are written to a report file
instead of being inserted, so quest.db's foreign keys are never weakened.

This is a one-shot, pre-release cutover: run it with the weft daemon quiesced so
no new quest writes land after the backup snapshot is taken.

Stop all project processes and SQLite clients, then use --project-store --dry-run
to compare counts and timestamps in both stores, including WAL data.
If the canonical store is authoritative, use --project-store --archive-legacy
--confirm-preview <id> to preserve it. Use --project-store for cutover only when
the legacy store is authoritative and the canonical destination is vacant.`,
	Args: cobra.NoArgs,
	RunE: runQuestMigrate,
}

func runQuestMigrate(cmd *cobra.Command, _ []string) error {
	if projectStore, _ := cmd.Flags().GetBool("project-store"); projectStore {
		return runProjectStoreMigration(cmd)
	}
	if cmd.Flags().Changed("dry-run") || cmd.Flags().Changed("json") || cmd.Flags().Changed("archive-legacy") || cmd.Flags().Changed("confirm-preview") {
		return projectStoreExitError{code: 2, message: "--dry-run, --json, --archive-legacy and --confirm-preview require --project-store"}
	}
	root := projectRoot()

	source, _ := cmd.Flags().GetString("source")
	questDB, _ := cmd.Flags().GetString("quest-db")
	if source == "" || questDB == "" {
		if err := requireProjectRoot(root); err != nil {
			return err
		}
		if err := boundProject().prepareWrite(); err != nil {
			return err
		}
	}
	if source == "" {
		source = filepath.Join(root, storepaths.DirName, storepaths.LegacyProjectDBFileName)
	}
	if questDB == "" {
		questDB = filepath.Join(root, ".weft", "quest.db")
	}
	backup, _ := cmd.Flags().GetString("backup")
	report, _ := cmd.Flags().GetString("report")

	result, err := migrate.Cutover(cmd.Context(), migrate.Options{
		SourceDBPath: source,
		QuestDBPath:  questDB,
		BackupPath:   backup,
		ReportPath:   report,
	})
	if err != nil {
		return err
	}

	out, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("rendering cutover summary: %w", err)
	}
	if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(out)); err != nil {
		return fmt.Errorf("writing cutover summary: %w", err)
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(),
		"\nCutover complete: %d valid quest(s) copied into %s; %d orphan row(s) written to %s; backup at %s\n",
		result.ValidCount("quests"), result.QuestDB, result.OrphanCount(), result.ReportPath, result.BackupDB); err != nil {
		return fmt.Errorf("writing cutover message: %w", err)
	}
	return nil
}
