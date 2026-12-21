package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/adhocstate"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/cli/recoverbindingflags"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var recoverBindingCmd = &cobra.Command{
	Use: "recover-binding <binding-id>", Short: "Audit and settle one retained ad hoc task binding",
	Args: cobra.ExactArgs(1), RunE: unboundInvocation,
}

func init() {
	for _, flag := range recoverbindingflags.Flags {
		usage := flag.Usage
		if flag.Required {
			usage += " (required)"
		}
		if flag.Bool {
			recoverBindingCmd.Flags().Bool(flag.Name, false, usage)
		} else {
			recoverBindingCmd.Flags().String(flag.Name, "", usage)
		}
	}
	adhocCmd.AddCommand(recoverBindingCmd)
}

func runRecoverBinding(cmd *cobra.Command, args []string, inputs runtimepath.ProcessInputs) (err error) {
	root, _ := cmd.Flags().GetString("root")
	digest, _ := cmd.Flags().GetString("expected-record")
	reason, _ := cmd.Flags().GetString("reason")
	override, _ := cmd.Flags().GetString("allow-unknown")
	attestation, _ := cmd.Flags().GetString("legacy-host-attestation")
	accept, _ := cmd.Flags().GetBool("accept-unproven-drain")
	rev, _ := cmd.Flags().GetString("expected-revision")
	revision, parseErr := strconv.ParseUint(rev, 10, 64)
	if cmd.Flags().Changed("expected-revision") && (!accept || parseErr != nil || revision == 0) {
		return errors.New("--expected-revision requires --accept-unproven-drain and a positive binding revision")
	}
	req := adhoclease.BindingRecoveryRequest{AcceptUnprovenDrain: accept, ExpectedRevision: revision, BindingID: args[0], ExpectedRecord: digest, Reason: reason, AllowUnknown: override, LegacyHostAttestation: attestation}
	if err := req.Validate(); err != nil {
		return err
	}
	if cmd.Flags().Changed("allow-unknown") && override == "" {
		return errors.New("--allow-unknown requires a nonblank justification")
	}
	if cmd.Flags().Changed("legacy-host-attestation") && attestation == "" {
		return errors.New("--legacy-host-attestation requires a nonblank statement")
	}
	if !filepath.IsAbs(root) || explicitDBSelection() {
		return errors.New("recover-binding requires an absolute --root and uses the original authority journal")
	}
	if err := requireRecoveryOperator(inputs, "recover-binding"); err != nil {
		return err
	}
	source, layout, err := workspaceRecoveryScopeWithInputs(cmd, inputs.Paths)
	if err != nil {
		return err
	}
	req.Source = source
	state, err := adhocstate.Resolve(cmd.Context(), inputs.Paths, source)
	if err != nil {
		return err
	}
	path := filepath.Join(state.StoreRoot, storepaths.DirName, storepaths.DaemonDBFileName)
	if err := validateIssuerJournalScope(path); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	finish, err := maintenance.EnterHost(ctx, source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, finish()) }()
	authority, err := openWorkspaceRecoveryAttachment(ctx, source, layout, inputs.Paths)
	if err != nil {
		var mode *adhoclease.JournalModeError
		if errors.As(err, &mode) {
			return err
		}
		return errors.New(bindingAuthorityUnavailable)
	}
	defer func() { err = errors.Join(err, authority.Close()) }()
	operation := authority.BindingRecoveryOperationID(req.BindingID)
	if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "recover-binding operation_id=%s\n", operation); err != nil {
		return err
	}
	recovery, result, err := authority.BeginBindingRecovery(ctx, req)
	if err != nil {
		if errors.Is(err, adhoclease.ErrBindingNotFound) || errors.Is(err, adhoclease.ErrBindingOwnerUnproven) || errors.Is(err, adhoclease.ErrBindingRecoveryConflict) ||
			errors.Is(err, adhoclease.ErrBindingOwnerLive) || errors.Is(err, adhoclease.ErrBindingDrainUnproven) {
			return err
		}
		return bindingRecoveryDiagnostic(errors.New(adhoclease.BindingRecoveryIncomplete), operation, "unknown", req, inputs.Paths.RuntimeDir)
	}
	if result == nil {
		value, err := taskcoord.SettleBinding(ctx, recovery, func(ctx context.Context, r *adhoclease.BindingRecovery) (taskcoord.Call, func() error, error) {
			session, err := plugin.OpenAdhocRecoverySession(ctx, source, r.Provider(), inputs.Paths, r, func(root string, cfg *config.Config, selected []plugin.DiscoveredPlugin) coreplugin.ConfigSnapshot {
				return authconfig.BuildPluginConfigSnapshot(root, "", cfg, selected)
			})
			if err != nil {
				return nil, nil, err
			}
			return session.Call, session.Close, nil
		})
		if err != nil {
			return bindingRecoveryDiagnostic(err, operation, recovery.AuditState(ctx), req, inputs.Paths.RuntimeDir)
		}
		result = &value
	}
	result.NextPolicy += dispatch.RecoveredDispatchAdvice(ctx, source, state.StoreRoot, *result)
	jsonMode, _ := cmd.Flags().GetBool("json")
	if jsonMode {
		err = json.NewEncoder(cmd.OutOrStdout()).Encode(result)
	} else {
		settlement := ""
		if result.Settlement != "" {
			settlement = " settlement=" + result.Settlement
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "settled binding=%s run=%s issuer_epoch=%s operation_id=%s replayed=%t%s\n%s\n", result.BindingID, result.RunID, result.IssuerEpoch, operation, result.Replayed, settlement, result.NextPolicy)
	}
	if err != nil {
		return bindingRecoveryDiagnostic(err, operation, "confirmed", req, inputs.Paths.RuntimeDir)
	}
	return nil
}

func bindingRecoveryDiagnostic(err error, operation, state string, req adhoclease.BindingRecoveryRequest, runtimeDir string) error {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	next := "weft adhoc recover-binding " + req.BindingID + " --root " + quote(req.Source) + " --expected-record " + req.ExpectedRecord + " --reason " + quote(req.Reason)
	if req.AcceptUnprovenDrain {
		next += " --accept-unproven-drain --expected-revision " + strconv.FormatUint(req.ExpectedRevision, 10)
	}
	if req.AllowUnknown != "" {
		next += " --allow-unknown " + quote(req.AllowUnknown)
	}
	if req.LegacyHostAttestation != "" {
		next += " --legacy-host-attestation " + quote(req.LegacyHostAttestation)
	}
	if state == "unknown" || errors.Is(err, adhoclease.ErrBindingRecoveryConflict) {
		next = "weft workspace recovery-list --root " + quote(req.Source)
	}
	if runtimeDir != "" {
		next = "WEFT_RUNTIME_DIR=" + quote(runtimeDir) + " " + next
	}
	return fmt.Errorf("%w. Binding recovery operation %s is %s. Run %s", err, operation, state, next)
}
