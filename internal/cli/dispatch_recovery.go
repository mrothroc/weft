package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"io"
	"os"
	"path/filepath"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/storepaths"
)

func newDispatchRecoveryCommand() *cobra.Command {
	parent := &cobra.Command{Use: "dispatch-recovery", Short: "Inspect and audit recovery of uncertain dispatch lifecycle effects"}
	for _, action := range []string{"inspect", "begin", "complete"} {
		command := &cobra.Command{Use: action, Args: cobra.NoArgs, SilenceUsage: true, RunE: runDispatchRecovery}
		command.Flags().String("root", "", "absolute project root containing the existing daemon journal")
		command.Flags().String("admission-key", "", "recorded occurrence key")
		command.Flags().String("run-id", "", "exact recorded run")
		command.Flags().String("scope", "", "exact scope if the journal contains ambiguity")
		command.Flags().String("actor", "", "operator identity recorded in the audit")
		if action == "begin" {
			command.Flags().String("expected-plan", "", "plan digest from inspect")
		}
		if action == "complete" {
			command.Flags().String("recovery-id", "", "current recovery identifier")
			command.Flags().String("evidence-file", "", "versioned operator drain and effect evidence JSON")
		}
		parent.AddCommand(command)
	}
	return parent
}
func init() { rootCmd.AddCommand(newDispatchRecoveryCommand()) }
func runDispatchRecovery(cmd *cobra.Command, _ []string) error {
	root, _ := cmd.Flags().GetString("root")
	actor, _ := cmd.Flags().GetString("actor")
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return errors.New("--root must be an absolute normalized project root")
	}
	key, _ := cmd.Flags().GetString("admission-key")
	run, _ := cmd.Flags().GetString("run-id")
	scope, _ := cmd.Flags().GetString("scope")
	if key == "" || run == "" || actor == "" {
		return errors.New("--admission-key, --run-id and --actor are required")
	}
	journal := admissionstore.New(filepath.Join(root, storepaths.DirName, storepaths.DaemonDBFileName))
	sel := admissionstore.RecoverySelector{Key: key, RunID: run, Scope: scope}
	var view admissionstore.RecoveryView
	var err error
	switch cmd.Name() {
	case "inspect":
		view, err = journal.InspectRecovery(cmd.Context(), sel, actor)
	case "begin":
		plan, _ := cmd.Flags().GetString("expected-plan")
		if strings.TrimSpace(plan) == "" {
			return errors.New("--expected-plan is required")
		}
		view, err = journal.BeginRecovery(cmd.Context(), sel, actor, plan)
	case "complete":
		id, _ := cmd.Flags().GetString("recovery-id")
		file, _ := cmd.Flags().GetString("evidence-file")
		if id == "" || file == "" {
			return errors.New("--recovery-id and --evidence-file are required")
		}
		handle, e := os.Open(file)
		if e != nil {
			return e
		}
		defer func() { _ = handle.Close() }()
		var evidence admissionstore.RecoveryEvidence
		raw, e := io.ReadAll(handle)
		if e != nil {
			return e
		}
		if err = jsonstrict.Decode(raw, &evidence); err != nil {
			return fmt.Errorf("recovery evidence: %w", err)
		}

		if evidence.RecoveryID != id {
			return errors.New("evidence recovery_id does not match --recovery-id")
		}
		view, err = journal.CompleteRecovery(cmd.Context(), sel, actor, evidence)
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(view)
}
