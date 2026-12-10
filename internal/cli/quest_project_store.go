package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/internal/quest/migrate"
)

type projectStoreExitError struct {
	code    int
	message string
}

func (e projectStoreExitError) Error() string { return e.message }
func (e projectStoreExitError) ExitCode() int { return e.code }

func runProjectStoreMigration(cmd *cobra.Command) error {
	dryRun, _ := cmd.Flags().GetBool("dry-run")
	asJSON, _ := cmd.Flags().GetBool("json")
	return renderProjectStoreMigration(cmd, projectStoreMigration(cmd, dryRun), asJSON)
}

func renderProjectStoreMigration(cmd *cobra.Command, result migrate.ProjectStoreResult, asJSON bool) error {
	if asJSON {
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(result); err != nil {
			return err
		}
	} else if result.Error == nil {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s. Legacy store %q, canonical store %q, quest store %q.\n", result.Status, result.SourceDB, result.SDLCDB, result.QuestDB); err != nil {
			return err
		}
	}
	if !asJSON {
		if err := renderProjectStoreEvidence(cmd.OutOrStdout(), result); err != nil {
			return err
		}
		for _, item := range []struct{ label, path string }{
			{"Backup", result.BackupDB}, {"Quest orphan report", result.ReportPath}, {"Archive", result.ArchiveDir}, {"Recovery copy", result.RecoveryDir}, {"Pending archive record", result.PendingPath}, {"Staging", result.StagingDir},
		} {
			if item.path != "" {
				if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "%s at %q\n", item.label, item.path); err != nil {
					return err
				}
			}
		}
	}
	if result.Error == nil {
		return nil
	}
	code := 2
	if result.Status == "failed" || result.Status == "incomplete" {
		code = 1
	}
	return projectStoreExitError{code: code, message: result.Error.Message + " " + result.Error.NextAction}
}

func renderProjectStoreEvidence(w io.Writer, result migrate.ProjectStoreResult) error {
	for _, store := range result.Comparison {
		if _, err := fmt.Fprintf(w, "%s (%s) %s\n", store.Path, store.Status, store.Error); err != nil {
			return err
		}
		for _, file := range store.Files {
			if _, err := fmt.Fprintf(w, "  %s  %d bytes  modified %s\n", file.Name, file.Size, timefmt.Format(file.Modified)); err != nil {
				return err
			}
		}
		for _, table := range store.Tables {
			if _, err := fmt.Fprintf(w, "  %s  %d records  latest creation %s  latest update %s\n", table.Name, table.Count, projectStoreTime(table.Created), projectStoreTime(table.Updated)); err != nil {
				return err
			}
		}
	}
	if result.PreviewID != "" {
		if _, err := fmt.Fprintf(w, "Archive confirmation ID %s\n", result.PreviewID); err != nil {
			return err
		}
	}
	if result.Advice != "" && (result.Error == nil || result.Error.NextAction != result.Advice) {
		_, err := fmt.Fprintln(w, result.Advice)
		return err
	}
	return nil
}

func projectStoreTime(stamp *time.Time) string {
	if stamp == nil {
		return "unknown"
	}
	return timefmt.Format(*stamp)
}

func projectStoreMigration(cmd *cobra.Command, dryRun bool) (result migrate.ProjectStoreResult) {
	root := projectRoot()
	result = migrate.NewProjectStoreResult(root, dryRun)
	result.ArchiveOnly, _ = cmd.Flags().GetBool("archive-legacy")
	confirm, _ := cmd.Flags().GetString("confirm-preview")
	if dryRun && result.ArchiveOnly || !result.ArchiveOnly && cmd.Flags().Changed("confirm-preview") || result.ArchiveOnly && confirm == "" {
		result.Refuse("invalid_mode", "Archive apply requires --archive-legacy and --confirm-preview <id> without --dry-run.", "Run weft quest-migrate --project-store --dry-run first.")
		return result
	}
	if err := requireProjectRoot(root); err != nil {
		result.Refuse("project_required", err.Error(), "Run migration from the selected project.")
		return result
	}

	for _, name := range []string{"source", "quest-db", "backup", "report"} {
		if cmd.Flags().Changed(name) {
			result.Refuse("invalid_mode", fmt.Sprintf("--%s cannot be combined with --project-store.", name), "Use project defaults or the standalone quest cutover.")
			return result
		}
	}
	if explicitDBSelection() {
		result.Refuse("invalid_mode", "--db and WEFT_DB cannot be combined with --project-store.", "Remove --db and unset WEFT_DB.")
		return result
	}
	finish, err := maintenance.EnterHost(cmd.Context(), root)
	if err != nil {
		result.Refuse("maintenance_admission_refused", err.Error(), "Wait for the active maintenance intent to clear.")
		return result
	}
	defer func() {
		if err := finish(); err != nil && result.Error == nil {
			result.Refuse("maintenance_finish_failed", err.Error(), "Check the reported store paths before retrying.")
			result.Status = "failed"
		}
	}()
	cfg, err := config.Resolve(root)
	if err != nil {
		result.Refuse("provider_unavailable", err.Error(), "Check the project configuration.")
		return result
	}
	pm := plugin.NewPluginManager()
	defer func() {
		if err := pm.Close(); err != nil {
			if result.Error != nil {
				result.Error.Message += fmt.Sprintf("\nProvider shutdown also failed: %v", err)
				return
			}
			result.Refuse("provider_shutdown_failed", err.Error(), "Check the reported store paths before retrying.")
			result.Status = "failed"
		}
	}()
	// The cutover protocol resolves and inspects the legacy source itself.
	if err := resolveWorkspacePlugins(pm, root, getAPIURL(), cfg.Config, false); err != nil {
		result.Refuse("provider_unavailable", err.Error(), "Select an active weft-local storage provider.")
		return result
	}
	router := plugin.NewComponentRouter(pm)
	if router.StorageProviderName() != "weft-local" || !router.StorageProviderConsumesLocalStore() || router.StorageProviderTransport() != "stdio" {
		result.Refuse("provider_unavailable", "Project-store cutover requires the active local weft-local storage provider.", "Check weft plugin list and select weft-local storage.")
		return result
	}
	operation := "apply"
	if dryRun {
		operation = "plan"
	} else if result.ArchiveOnly {
		operation = "archive"
	}
	raw, pe, err := storageclient.New(router).Route(cmd.Context(), migrate.ProjectStoreMethod, migrate.ProjectStoreRequest{Operation: operation, ConfirmPreview: confirm})
	if err != nil {
		result.Refuse("provider_call_failed", err.Error(), "Check the project store state and any reported backup before retrying.")
		result.Status = "failed"
		return result
	}
	return projectStoreMigrationReply(result, raw, pe)
}

func projectStoreMigrationReply(result migrate.ProjectStoreResult, raw json.RawMessage, pe *plugin.ProtocolError) migrate.ProjectStoreResult {
	if pe != nil {
		detail, ok := pe.Details[migrate.ProjectStoreResultDetail]
		if pe.ErrorKind() != migrate.ProjectStoreFinishErrorKind || !ok {
			result.Refuse("provider_refused", pe.Error(), "Check that the weft-local provider supports project-store migration.")
			return result
		}
		recovery, err := json.Marshal(detail)
		if err != nil {
			result.Refuse("invalid_provider_result", err.Error(), "Check the project store state and any reported backup before retrying.")
			result.Status = "failed"
			return result
		}
		raw = recovery
	}
	var reply migrate.ProjectStoreResult
	if err := json.Unmarshal(raw, &reply); err != nil || reply.Status == "" || reply.SourceDB != result.SourceDB || reply.SDLCDB != result.SDLCDB || reply.QuestDB != result.QuestDB || reply.DryRun != result.DryRun || reply.ArchiveOnly != result.ArchiveOnly ||
		(reply.Status == "archived") != (result.ArchiveOnly && reply.Error == nil && reply.Status != "no_legacy_store") {
		result.Refuse("invalid_provider_result", "The provider returned an invalid project-store result.", "Check the project store state and any reported backup before retrying.")
		result.Status = "failed"
		return result
	}
	if pe != nil {
		if reply.Error == nil {
			reply.Refuse(migrate.ProjectStoreFinishErrorKind, pe.Message, "Check the reported store paths before retrying.")
			reply.Status = "failed"
		} else {
			reply.Error.Message += fmt.Sprintf("\nMaintenance teardown also failed: %v", pe.Message)
		}
	}
	return reply
}
