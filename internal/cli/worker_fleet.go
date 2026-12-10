package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/poolstore"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const fleetOutputVersion = 1

var (
	errFleetConfig = &transport.ProtocolError{
		Code: "FLEET_CONFIG_INVALID", Message: "supply a valid operator-owned fleet configuration outside the checkout",
	}
	errFleetArguments = &transport.ProtocolError{
		Code: "FLEET_ARGUMENT_INVALID", Message: "check the worker fleet command arguments and flags",
	}
	errFleetStore = &transport.ProtocolError{
		Code: "FLEET_STORE_UNAVAILABLE", Message: "check the configured project's pool store and maintenance status",
	}
	errFleetWorker = &transport.ProtocolError{
		Code: "FLEET_ENROLLMENT_MISMATCH", Message: "select a worker configured in the fleet file",
	}
	errFleetOutput = &transport.ProtocolError{
		Code: "FLEET_OUTPUT_FAILED", Message: "could not write the fleet command result",
	}
)

var workerFleetCmd = &cobra.Command{Use: "fleet", Short: "Manage self-hosted worker enrollment"}
var workerFleetEnrollCmd = &cobra.Command{
	Use: "enroll WORKER_ID", Short: "Prove SSH readiness and commit a new enrollment, or render its setup", RunE: unboundInvocation,
}
var workerFleetListCmd = &cobra.Command{Use: "list", Short: "List committed fleet enrollments", RunE: unboundInvocation}

func init() {
	workerFleetEnrollCmd.Flags().Bool("print-ssh", false, "print public SSH provisioning without enrolling")
	workerFleetEnrollCmd.Flags().Bool("json", false, "emit the versioned provisioning object")
	workerFleetListCmd.Flags().String("output-format", "table", "output format (table or json)")
	for _, cmd := range fleetAdminCommands() {
		cmd.Flags().String("config", "", "path to the operator-owned fleet JSON configuration")
		// The startup journal has already enrolled this process. These
		// host-owned commands need neither App startup nor App teardown.
		cmd.PersistentPreRunE = fleetAdminNoApp
		cmd.PersistentPostRunE = fleetAdminNoApp
		cmd.SetFlagErrorFunc(func(*cobra.Command, error) error { return errFleetArguments })
	}
	for _, cmd := range fleetAdminCommands() {
		cmd.Args = fleetArgCount(1)
	}
	workerFleetListCmd.Args = fleetArgCount(0)
	workerFleetCmd.AddCommand(fleetAdminCommands()...)
	workerCmd.AddCommand(workerFleetCmd)
}

func fleetAdminNoApp(*cobra.Command, []string) error { return nil }

func fleetAdminCommands() []*cobra.Command {
	return []*cobra.Command{workerFleetEnrollCmd, workerFleetListCmd, workerFleetRotateCmd, workerFleetRevokeCmd, workerFleetReenrollCmd}
}

func fleetArgCount(want int) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != want {
			return errFleetArguments
		}
		return nil
	}
}

func isFleetAdminCommand(cmd *cobra.Command) bool {
	return slices.Contains(fleetAdminCommands(), cmd)
}

func executeFleetAdmin() {
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	restore := preserveCommandContexts(rootCmd)
	err := rootCmd.Execute()
	restore()
	if err != nil {
		exitFleetError(rootCmd, err)
	}
	slog.SetDefault(previous)
}

func exitFleetError(cmd *cobra.Command, err error) {
	var public *transport.ProtocolError
	if !errors.As(err, &public) {
		public = errFleetOutput
	}
	_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(struct {
		Error *transport.ProtocolError `json:"error"`
	}{public})
	exitCLIProcess(1, false)
}

type fleetSSHSetup struct {
	Version        int      `json:"version"`
	KnownHosts     []string `json:"known_hosts"`
	AuthorizedKeys string   `json:"authorized_keys"`
}

func runWorkerFleetEnroll(cmd *cobra.Command, args []string, inputs runtimepath.Inputs) error {
	if printSSH, _ := cmd.Flags().GetBool("print-ssh"); printSSH {
		return runWorkerFleetPrintSSH(cmd, args[0])
	}
	return runWorkerFleetActivate(cmd, args[0], inputs)
}

// runWorkerFleetPrintSSH renders the proposal's public provisioning. It
// opens no store and changes nothing.
func runWorkerFleetPrintSSH(cmd *cobra.Command, workerID string) error {
	path, _ := cmd.Flags().GetString("config")
	cfg, err := loadFleetConfig(path)
	if err != nil {
		return err
	}
	proposal, ok := cfg.Workers[workerID]
	if !ok {
		return errFleetWorker
	}
	return printFleetSetup(cmd, proposal)
}

func runWorkerFleetList(cmd *cobra.Command, inputs runtimepath.Inputs) error {
	format, _ := cmd.Flags().GetString("output-format")
	if format != "json" && format != "table" {
		return errFleetArguments
	}
	path, _ := cmd.Flags().GetString("config")
	cfg, err := loadFleetConfig(path)
	if err != nil {
		return err
	}
	journal := filepath.Join(cfg.ProjectRoot, storepaths.DirName, storepaths.DaemonDBFileName)
	if err := validateIssuerJournalScope(journal); err != nil {
		return errFleetStore
	}
	finish, err := maintenanceCommandScope(cmd, cfg.ProjectRoot, "fleet-list", inputs)
	if err != nil {
		return errFleetStore
	}
	defer finish()
	store, err := poolstore.Open(cmd.Context(), cfg.ProjectRoot, nil)
	if err != nil {
		return errFleetStore
	}
	enrollments, err := store.List(cmd.Context(), cfg.ProjectRoot)
	if errors.Join(err, store.Close()) != nil {
		return errFleetStore
	}
	if format == "json" {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(summarizeFleet(enrollments))
	}
	return printFleetTable(cmd.OutOrStdout(), enrollments)
}

func printFleetTable(out io.Writer, enrollments []poolstore.Enrollment) error {
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if _, err := fmt.Fprintln(table, "WORKER\tHOST\tPORT\tLOGIN\tPROFILE\tSTATE\tREVISION"); err != nil {
		return err
	}
	for _, e := range enrollments {
		if _, err := fmt.Fprintf(table, "%s\t%s\t%d\t%s\t%s\t%s\t%d\n",
			e.WorkerID, e.Host, e.Port, e.Login, e.LauncherProfile, e.State, e.Revision); err != nil {
			return err
		}
	}
	return table.Flush()
}

type fleetEnrollmentSummary struct {
	ProjectRoot         string   `json:"project_root"`
	EnrollmentID        string   `json:"enrollment_id"`
	WorkerID            string   `json:"worker_id"`
	Revision            uint64   `json:"revision"`
	State               string   `json:"state"`
	Host                string   `json:"host"`
	Port                int      `json:"port"`
	Login               string   `json:"login"`
	LauncherProfile     string   `json:"launcher_profile"`
	NativeScopeID       string   `json:"native_scope_id"`
	HostKeyFingerprints []string `json:"host_key_fingerprints"`
	IdentityFingerprint string   `json:"identity_fingerprint"`
	CreatedAt           string   `json:"created_at"`
	UpdatedAt           string   `json:"updated_at"`
	RevokedAt           *string  `json:"revoked_at"`
}

type fleetListResult struct {
	Version     int                      `json:"version"`
	Enrollments []fleetEnrollmentSummary `json:"enrollments"`
}

func summarizeFleet(records []poolstore.Enrollment) fleetListResult {
	result := fleetListResult{Version: fleetOutputVersion, Enrollments: make([]fleetEnrollmentSummary, 0, len(records))}
	for _, e := range records {
		result.Enrollments = append(result.Enrollments, fleetEnrollmentSummary{
			ProjectRoot: e.ProjectRoot, EnrollmentID: e.EnrollmentID, WorkerID: e.WorkerID,
			Revision: e.Revision, State: e.State, Host: e.Host, Port: e.Port, Login: e.Login,
			LauncherProfile: e.LauncherProfile, NativeScopeID: e.NativeScopeID,
			HostKeyFingerprints: e.HostKeyFingerprints, IdentityFingerprint: e.IdentityFingerprint,
			CreatedAt: e.CreatedAt, UpdatedAt: e.UpdatedAt, RevokedAt: e.RevokedAt,
		})
	}
	return result
}
