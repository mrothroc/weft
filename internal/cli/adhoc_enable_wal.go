package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var adhocEnableWALCmd = &cobra.Command{
	Use:   "enable-wal",
	Short: "Enable WAL on the existing project daemon journal",
	Long:  "Use this after the ad hoc issuer refuses a non-WAL journal. Stop daemons and workers using the source project and back up its .weft/daemon.db first. The command reports the observed journal mode.",
	Args:  validateAdhocEnrollArgs,
	RunE:  unboundInvocation,
}

func init() {
	adhocEnableWALCmd.Flags().String("root", "", "absolute existing source directory (required)")
	adhocEnableWALCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &issuerContextCommandError{public: enrollmentFailure("adhoc_enrollment_invalid_argument"), cause: err}
	})
	adhocCmd.AddCommand(adhocEnableWALCmd)
}

func runAdhocEnableWAL(cmd *cobra.Command, _ []string, inputs runtimepath.Inputs) (err error) {
	defer func() {
		if err != nil {
			err = &issuerContextCommandError{public: safeEnableWALError(err), cause: err}
		}
	}()
	requested, _ := cmd.Flags().GetString("root")
	root, journal, err := resolveAdhocJournal(requested)
	if err != nil {
		return err
	}
	if err = validateIssuerJournalScope(journal); err != nil {
		return err
	}
	if _, err = os.Lstat(journal); err != nil {
		return err
	}
	closeScope, err := maintenanceCommandScope(cmd, root, "command", inputs)
	if err != nil {
		return err
	}
	defer closeScope()
	ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
	defer cancel()
	mode, err := admissionstore.New(journal).EnableWAL(ctx)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), mode)
	return err
}

func safeEnableWALError(err error) *transport.ProtocolError {
	var mode *adhoclease.JournalModeError
	var owner *sqliteguard.MaintenanceError
	var cohort *maintenance.Refusal
	var protocol *transport.ProtocolError
	switch {
	case errors.As(err, &mode):
		return journalModeRefusal(mode)
	case errors.As(err, &owner) && owner.Reason == "writer_blocked",
		errors.As(err, &cohort), errors.Is(err, admissionstore.ErrEffectBusy):
		return daemonproto.ErrorWithKind("CONFLICT", "could not reserve the daemon journal. Stop daemons and workers and wait for store maintenance to finish before retrying.", "adhoc_enrollment_filesystem_busy")
	case errors.Is(err, context.DeadlineExceeded):
		// The command's own deadline expired with no contention evidence:
		// a timeout, never an internal failure.
		return daemonproto.ErrorWithKind(transport.ProtocolCodeTimeout, "the daemon journal WAL check did not finish within the command deadline. Retry when the source project is idle.", "adhoc_enrollment_timeout")
	case errors.Is(err, os.ErrNotExist):
		return daemonproto.ErrorWithKind("NOT_FOUND", "no existing .weft/daemon.db at the source root", "adhoc_enrollment_missing")
	case errors.As(err, &protocol):
		return safeEnrollmentError(err)
	default:
		return daemonproto.ErrorWithKind("INTERNAL", "could not verify WAL on the daemon journal", "adhoc_enrollment_unavailable")
	}
}
