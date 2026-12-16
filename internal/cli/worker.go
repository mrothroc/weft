package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/internal/worker/workerscope"
)

var (
	newWorkerRegisterAuthClient = requireAuthPlugin
	// newWorkerCredentialSource is the single shared chain constructor
	// used by `weft worker register/refresh/revoke` AND the daemon's
	// worker-mode startup path (see daemon_worker.go). The previous
	// per-call ad-hoc keychain wiring caused register and daemon to
	// diverge — they wrote and read different stores. All call sites
	// now go through workercred.NewDefaultLoadChain so they cannot
	// drift again.
	newWorkerCredentialSource = func(workerID string) workercred.Source {
		return workercred.NewDefaultLoadChain(workerID)
	}
)

func init() {
	rootCmd.AddCommand(workerCmd)

	// --tenant is optional: when omitted we fall back to
	// the active session's tenant claim (JWT `tenant_id` / `tenant_ids` in the id_token).
	// The previous MarkFlagRequired broke the documented onboarding flow
	// (`auth login` -> `worker register`) for users whose session already
	// carried the tenant.
	workerRegisterCmd.Flags().String("tenant", "", "tenant ID (defaults to a single active session tenant; required when absent or ambiguous)")
	workerRegisterCmd.Flags().Bool("rebind-project-root", false, "explicitly rebind the worker to this project root or resume its pending registration")
	workerRegisterCmd.Flags().String("config", "", "path to daemon config file (default: .weft/daemon.yaml)")
	workerCmd.AddCommand(workerRegisterCmd)
	workerCmd.AddCommand(workerListCmd)
	workerCmd.AddCommand(newWorkerReleaseHoldCommand())
	workerCmd.AddCommand(newWorkerRecoverHoldProviderCommand())
	workerCmd.AddCommand(workerRefreshCmd)
	workerCmd.AddCommand(workerRevokeCmd)

	// The register/refresh/revoke subcommands are remote worker OPERATOR ops:
	// they mint/rotate/revoke worker credentials against the cloud daemon
	// backend. They register/appear only when the active daemon provider
	// advertises daemon:worker-operator (cloud only) — absent in OSS, where the
	// local backend advertises worker-lifecycle + scheduler-frontier but not
	// worker-operator. applyClusterCapabilityGates (root.go Execute) hides+blocks
	// them when the capability is unadvertised and prunes the now-empty parent.
	RegisterCapabilityGatedCommand(workerRegisterCmd, "daemon:worker-operator")
	RegisterCapabilityGatedCommand(workerRefreshCmd, "daemon:worker-operator")
	RegisterCapabilityGatedCommand(workerRevokeCmd, "daemon:worker-operator")

	// `worker list` renders the local worker-pool roster (runWorkerListRoster);
	// it is worker-lifecycle, NOT an operator op, so it is present in OSS (the
	// local backend advertises daemon:worker-lifecycle). Fleet columns
	// (remote/cloud) layer on via daemon:worker-fleet in cloud mode.
	RegisterCapabilityGatedCommand(workerListCmd, "daemon:worker-lifecycle")

	// `worker logs` (with the sibling start/stop/status verbs) is part of the
	// worker-lifecycle cluster, advertised by BOTH the local and cloud daemon
	// backends, so it is visible in OSS and cloud. It is still gated through the
	// same seam so that when NO daemon provider advertises daemon:worker-lifecycle
	// (e.g. plugins disabled) it is hidden+blocked and the empty parent pruned.
	workerLogsCmd.Flags().IntP("lines", "n", defaultWorkerLogsLines, "number of trailing log lines to print")
	workerCmd.AddCommand(workerLogsCmd)
	RegisterCapabilityGatedCommand(workerLogsCmd, "daemon:worker-lifecycle")
	workerCmd.AddCommand(workerEscalationsCmd)
	workerCmd.AddCommand(workerLivenessCmd)
	RegisterCapabilityGatedCommand(workerLivenessCmd, "daemon:worker-lifecycle")

	// `stop` is local worker-pool LIFECYCLE (identity-verified SIGTERM of local
	// pool members). It is available whenever the active daemon provider
	// advertises daemon:worker-lifecycle — the local backend advertises it, so
	// unlike the operator ops above `stop` is present in OSS mode.
	workerStopCmd.Flags().Bool("all", false, "stop every local pool worker")
	workerCmd.AddCommand(workerStopCmd)
	RegisterCapabilityGatedCommand(workerStopCmd, "daemon:worker-lifecycle")

	// `start` replaces the retired daemon worker mode. Foreground is the
	// default; -d detaches. The worker-only knobs (--skip-permissions, --quiet)
	// moved here from the former daemon command. The two hidden flags carry the id + log path
	// from the -d parent to its detached child (see worker_start.go). It joins the
	// same worker-lifecycle cluster as list/logs/stop.
	workerStartCmd.Flags().BoolP("detach", "d", false, "run the worker headless/detached (survives closing the terminal); prints its worker id")
	workerStartCmd.Flags().String("config", "", "path to daemon config file (default: .weft/daemon.yaml)")
	workerStartCmd.Flags().Bool("skip-permissions", false, "auto-approve all tool permissions for agentic executors (e.g. opencode --dangerously-skip-permissions, pi --approve)")
	workerStartCmd.Flags().Bool("silent", false, "suppress worker log output (foreground only; default logs to stderr)")
	workerStartCmd.Flags().Bool("quiet", false, "suppress executor stderr output (errors reported via structured results only)")
	workerStartCmd.Flags().Bool(flagHeadlessLogCollector, false, "internal: log collector")
	_ = workerStartCmd.Flags().MarkHidden(flagHeadlessLogCollector)
	workerStartCmd.Flags().String(flagHeadlessCohortParent, "", "internal: pending start correlation")
	_ = workerStartCmd.Flags().MarkHidden(flagHeadlessCohortParent)
	workerStartCmd.Flags().String(flagHeadlessWorkerID, "", "internal: detached worker id (set by weft worker start -d)")
	workerStartCmd.Flags().String(flagHeadlessLogPath, "", "internal: detached worker log path (set by weft worker start -d)")
	_ = workerStartCmd.Flags().MarkHidden(flagHeadlessWorkerID)
	_ = workerStartCmd.Flags().MarkHidden(flagHeadlessLogPath)
	workerCmd.AddCommand(workerStartCmd)
	RegisterCapabilityGatedCommand(workerStartCmd, "daemon:worker-lifecycle")
}

var workerCmd = &cobra.Command{
	Use:   "worker",
	Short: "Manage worker identity",
}

var workerRegisterCmd = &cobra.Command{
	Use:   "register [--tenant=TENANT_ID]",
	Short: "Register a remote worker and save its credential",
	Long:  "Run weft worker register to register a remote worker using the current user session, mint a worker credential, and save it to the worker credential source. The tenant defaults to a single active session tenant claim. Pass --tenant explicitly when there is no tenant claim or there are multiple tenants. A different existing project_root pin refuses without --rebind-project-root. Pending registration blocks startup, refresh and revoke; resume from its recorded target with --rebind-project-root.",
	RunE: func(cmd *cobra.Command, args []string) error {
		scopeID, _ := cmd.Flags().GetString("tenant")
		return runWorkerRegister(cmd, scopeID)
	},
}

var workerListCmd = newWorkerListCommand()

var workerRefreshCmd = &cobra.Command{
	Use:   "refresh WORKER_ID",
	Short: "Refresh a stored worker credential",
	Long:  "Run weft worker refresh WORKER_ID to rotate the stored worker credential in place.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runWorkerRefresh(cmd, args[0])
	},
}

var workerRevokeCmd = &cobra.Command{
	Use:   "revoke WORKER_ID",
	Short: "Revoke a worker credential",
	Long:  "Run weft worker revoke WORKER_ID to revoke the remote worker credential and delete the local credential.",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runWorkerRevoke(cmd, args[0])
	},
}

func runWorkerRegister(cmd *cobra.Command, scopeID string) error {
	scopeID = strings.TrimSpace(scopeID)

	// When --tenant was not supplied, derive it from the active session.
	// We only consult the session when the flag is empty so an explicit
	// --tenant=<id> remains an authoritative override, exactly as before.
	if scopeID == "" {
		authClient, cleanup, err := newWorkerRegisterAuthClient(cmd.Context())
		if err != nil {
			return fmt.Errorf("initializing auth: %w", err)
		}
		defer cleanup()

		session, sessionErr := authClient.GetSession(cmd.Context())
		if sessionErr != nil {
			// No session at all: keep the historical actionable error
			// instead of leaking an obscure auth error.
			return fmt.Errorf("--tenant is required")
		}
		resolved := resolveTenantFromSession(session)
		switch {
		case resolved.OK:
			scopeID = resolved.TenantID
		case len(resolved.Candidates) > 1:
			return fmt.Errorf(
				"multiple tenants in active session: %s; pass --tenant=<id> to disambiguate",
				strings.Join(resolved.Candidates, ", "),
			)
		default:
			// Decode failed or no claim — fall back to the original
			// actionable error so the message stays consistent.
			return fmt.Errorf("--tenant is required")
		}
	}

	root := projectRoot()
	rebind, _ := cmd.Flags().GetBool("rebind-project-root")
	if os.Getenv(workercred.EnvCredentialVariable) != "" {
		return fmt.Errorf("unset WEFT_WORKER_CREDENTIAL before worker register")
	}
	requestedID, err := defaultCLIWorkerID()
	if err != nil {
		return err
	}
	defaultID, pointerErr := workercred.ReadDefaultWorkerID()
	if pointerErr != nil && !rebind {
		return fmt.Errorf("read default worker id: %w", pointerErr)
	}
	configPath, _ := cmd.Flags().GetString("config")
	if root == "" {
		// Configuration and workspace diagnostics are read-only. Keep them
		// ahead of admission without passing an empty root to pin validation.
		cfg, err := loadDaemonConfig(root, configPath)
		if err != nil {
			return err
		}
		if _, err := validateWorkerStartupConfig(cfg, root); err != nil {
			return err
		}
		return requireProjectRoot(root)
	}
	if err := workerscope.RefuseProductionIdentity(defaultID); err != nil {
		return err
	}
	var resuming *workerRegistration
	for _, id := range []string{requestedID, defaultID} {
		if id == "" {
			continue
		}
		state, inspectErr := inspectWorkerRegistration(id, root, scopeID, rebind)
		if inspectErr != nil {
			return inspectErr
		}
		if state.retry {
			if resuming != nil && resuming.intent.WorkerID != id {
				return state.incomplete("multiple pending identities; select the recorded identity before retry")
			}
			resuming = state
		}
	}
	cfg, err := loadDaemonConfig(root, configPath)
	if err != nil {
		return err
	}
	setup, err := prepareWorkerExecution(cmd.Context(), cfg, root, requestedID, executor.VerbosityDefault)
	if err != nil {
		return err
	}
	setup.logCapacity()
	identity := setup.identity
	identity.Version = effectiveVersion()
	workerID, err := operatorRegisterWorker(cmd.Context(), identity, scopeID)
	if err != nil {
		return err
	}
	if err := workerscope.RefuseProductionIdentity(workerID); err != nil {
		return err
	}

	if resuming != nil && resuming.intent.WorkerID != workerID {
		return resuming.incomplete("provider returned a different worker identity during retry")
	}
	authoritative, err := inspectWorkerRegistration(workerID, root, scopeID, rebind)
	if err != nil {
		return err
	}
	// A torn discovery pointer is repairable only through validated pending
	// intent for the provider-returned identity, never by guessing a new binding.
	if pointerErr != nil && !authoritative.retry {
		return fmt.Errorf("read default worker id: %w", pointerErr)
	}
	credential, err := operatorMintCredential(cmd.Context(), workerID, scopeID)
	if err != nil {
		return err
	}
	if err := validateWorkerCredential(credential); err != nil {
		return err
	}

	if credential.WorkerID != workerID || credential.GetScope() != scopeID {
		return fmt.Errorf("minted worker credential identity or scope does not match registration")
	}
	// Admission precedes all local writes. The pending marker protects even an
	// old credential that would otherwise match the newly written pin.
	registration, err := beginWorkerRegistration(workerID, root, scopeID, rebind)
	if err != nil {
		return err
	}
	defer registration.close()
	targetPin, err := readRegistrationPin(registration.pinPath)
	if err != nil {
		return registration.incomplete("target pin could not be validated")
	}
	if targetPin == nil || *targetPin != root {
		if err := writeWorkerProjectRootPin(registration.pinPath, root); err != nil {
			return registration.incomplete("target pin write did not complete")
		}
	}
	source := newWorkerCredentialSource(credential.WorkerID)
	if err := workerRegistrationCheckpoint("source-created"); err != nil {
		return registration.incomplete("credential source construction did not complete")
	}
	if err := source.Save(credential); err != nil {
		return registration.incomplete("credential save did not complete; stored material may be old or new")
	}
	if err := workerRegistrationCheckpoint("credential-saved"); err != nil {
		return registration.incomplete("credential save finalisation was interrupted")
	}
	finalPin, err := readRegistrationPin(registration.pinPath)
	if err != nil || finalPin == nil || *finalPin != root {
		return registration.incomplete("final pin does not match registration")
	}
	if err := workerRegistrationCheckpoint("pin-finalized"); err != nil {
		return registration.incomplete("final pin validation was interrupted")
	}
	if _, err := workercred.WriteDefaultWorkerID(credential.WorkerID); err != nil {
		return registration.incomplete("default worker pointer write did not complete")
	}
	if err := workerRegistrationCheckpoint("pointer-written"); err != nil {
		return registration.incomplete("default worker pointer finalisation was interrupted")
	}
	pointer, err := workercred.ReadDefaultWorkerID()
	if err != nil || pointer != workerID {
		return registration.incomplete("default worker pointer verification failed")
	}
	if err := workerRegistrationCheckpoint("pointer-verified"); err != nil {
		return registration.incomplete("default worker pointer verification was interrupted")
	}
	if err := registration.complete(); err != nil {
		return err
	}
	if err := workerRegistrationCheckpoint("before-report"); err != nil {
		return fmt.Errorf("registration completed but reporting was interrupted: %w", err)
	}
	previous := registration.intent.PreviousRoot
	switch {
	case previous == nil:
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Bound worker %q project_root to %q.\n", workerID, root)
	case *previous != root:
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Rebound worker %q project_root: %q -> %q (--rebind-project-root).\n", workerID, *previous, root)
	default:
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Worker %q project_root remains %q.\n", workerID, root)
	}

	if os.Getenv("WEFT_WORKER_STDOUT") == "on" {
		raw, err := json.Marshal(credential)
		if err != nil {
			return fmt.Errorf("encode worker credential: %w", err)
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(raw)); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Saved worker credential for %s.\nNext step:\n  weft worker start\n", credential.WorkerID)
	return nil
}

// runWorkerListOperator lists registered remote workers for the current scope via
// the operator route. It is NO LONGER bound to `weft worker list` (that command
// now renders the local pool roster — see runWorkerListRoster); this operator
// credential listing belongs to the register/refresh/revoke family and, per the
// worker CLI design, is folded into the roster's cloud/fleet rows by a separate
// task. Kept + covered so the operator route does not silently rot.
func runWorkerListOperator(cmd *cobra.Command) error {
	workers, err := operatorListWorkers(cmd.Context())
	if err != nil {
		return err
	}
	items := make([]workerListItem, 0, len(workers))
	for _, worker := range workers {
		items = append(items, workerListItem{
			WorkerID: worker.WorkerID,
			ScopeID:  worker.ScopeID,
			LastSeen: worker.LastSeen,
			Revoked:  worker.Revoked,
		})
	}
	return printWorkerList(cmd.OutOrStdout(), items)
}

func runWorkerRefresh(cmd *cobra.Command, workerID string) error {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return fmt.Errorf("WORKER_ID is required")
	}
	if err := workerscope.RefuseProductionIdentity(workerID); err != nil {
		return err
	}

	if err := checkWorkerRegistrationPending(workerID); err != nil {
		return err
	}

	source := newWorkerCredentialSource(workerID)
	credential, err := source.Load()
	if err != nil {
		return fmt.Errorf("load worker credential: %w", err)
	}
	if credential.WorkerID == "" {
		credential.WorkerID = workerID
	}
	if credential.WorkerID != workerID {
		return fmt.Errorf("stored credential is for worker %q, not %q", credential.WorkerID, workerID)
	}

	// Route the rotation through the cloud daemon plugin over stdio. The host
	// owns no remote-provider wire types: worker_refresh_stored carries the stored
	// credential's worker_id + refresh_token + scope_id, the plugin performs
	// the no-auth body refresh against the remote provider, and returns the rotated credential
	// via daemonproto types (shared decodeWorkerCredentialWire expiry
	// translation). This is an operator op on a STORED credential — it does NOT
	// mutate any running worker plugin's held runtime credential.
	refreshed, err := operatorRefreshStoredCredential(cmd.Context(), credential)
	if err != nil {
		return err
	}
	if refreshed.WorkerID == "" {
		refreshed.WorkerID = credential.WorkerID
	}
	if refreshed.GetScope() == "" {
		refreshed.SetScope(credential.GetScope())
	}
	if err := validateWorkerCredential(refreshed); err != nil {
		return err
	}
	if refreshed.WorkerID != workerID {
		return fmt.Errorf("refreshed credential worker_id %q does not match requested worker %q", refreshed.WorkerID, workerID)
	}
	if refreshed.GetScope() != credential.GetScope() {
		return fmt.Errorf("refreshed credential tenant %q does not match stored tenant %q", refreshed.GetScope(), credential.GetScope())
	}
	if err := source.Save(refreshed); err != nil {
		return fmt.Errorf("save refreshed worker credential: %w", err)
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Refreshed worker credential for %s.\n", refreshed.WorkerID)
	return nil
}

func runWorkerRevoke(cmd *cobra.Command, workerID string) error {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return fmt.Errorf("WORKER_ID is required")
	}
	if err := workerscope.RefuseProductionIdentity(workerID); err != nil {
		return err
	}

	if err := checkWorkerRegistrationPending(workerID); err != nil {
		return err
	}

	source := newWorkerCredentialSource(workerID)
	credential, err := source.Load()
	if err != nil {
		return fmt.Errorf("load worker credential: %w", err)
	}
	if credential.WorkerID == "" {
		credential.WorkerID = workerID
	}
	if credential.WorkerID != workerID {
		return fmt.Errorf("stored credential is for worker %q, not %q", credential.WorkerID, workerID)
	}

	if err := operatorRevokeCredential(cmd.Context(), workerID); err != nil {
		return err
	}
	if err := source.Delete(); err != nil {
		return fmt.Errorf("delete local worker credential: %w", err)
	}
	// Clear the default pointer if it points at the worker we just
	// revoked. Leaving a stale pointer would cause the next daemon
	// start to fail loading a now-missing credential rather than
	// surfacing the actionable register message.
	if defaultID, err := workercred.ReadDefaultWorkerID(); err == nil && defaultID == workerID {
		if err := workercred.DeleteDefaultWorkerID(); err != nil {
			return fmt.Errorf("clear default worker pointer: %w", err)
		}
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Revoked worker credential for %s.\n", workerID)
	return nil
}

type workerListItem struct {
	WorkerID string     `json:"worker_id"`
	ScopeID  string     `json:"scope_id"`
	LastSeen *time.Time `json:"last_seen"`
	Revoked  bool       `json:"revoked"`
}

func printWorkerList(out io.Writer, workers []workerListItem) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := fmt.Fprintln(w, "WORKER_ID\tSCOPE_ID\tLAST_SEEN\tREVOKED"); err != nil {
		return err
	}
	for _, worker := range workers {
		lastSeen := "-"
		if worker.LastSeen != nil && !worker.LastSeen.IsZero() {
			// timefmt-format-allow: human-readable CLI worker listing, not a SQLite column
			lastSeen = worker.LastSeen.Format(time.RFC3339)
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\t%s\t%t\n", worker.WorkerID, worker.ScopeID, lastSeen, worker.Revoked); err != nil {
			return err
		}
	}
	return w.Flush()
}

func validateWorkerCredential(credential workercred.Credential) error {
	if err := credential.Admit(); err != nil {
		return err
	}
	switch {
	case credential.AccessToken == "":
		return fmt.Errorf("worker credential response missing access_token")
	case credential.RefreshToken == "":
		return fmt.Errorf("worker credential response missing refresh_token")
	case credential.WorkerID == "":
		return fmt.Errorf("worker credential response missing worker_id")
	case credential.GetScope() == "":
		return fmt.Errorf("worker credential response missing scope_id")
	default:
		return nil
	}
}

func defaultCLIWorkerID() (string, error) {
	if workerscope.TestMode() {
		return workerscope.StableWorkerID()
	}
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		hostname = "localhost"
	}
	return workerscope.ProductionStablePrefix + hostname, nil
}
