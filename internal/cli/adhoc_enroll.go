package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
)

var adhocEnrollCmd = &cobra.Command{Use: "enroll", Short: "Enroll or explicitly rotate host ad hoc authority", Args: validateAdhocEnrollArgs, RunE: unboundInvocation}

func init() {
	adhocEnrollCmd.Flags().String("root", "", "absolute existing source directory (required)")
	adhocEnrollCmd.Flags().Bool("rotate", false, "rotate the enrolled issuer after durable drain checks")
	adhocEnrollCmd.Flags().Bool("json", false, "emit the public enrollment snapshot")
	adhocEnrollCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &issuerContextCommandError{public: enrollmentFailure("adhoc_enrollment_invalid_argument"), cause: err}
	})
	adhocCmd.AddCommand(adhocEnrollCmd)
}

func validateAdhocEnrollArgs(cmd *cobra.Command, args []string) error {
	if err := cobra.NoArgs(cmd, args); err != nil {
		return &issuerContextCommandError{public: enrollmentFailure("adhoc_enrollment_invalid_argument"), cause: err}
	}
	return nil
}

func enrollmentFailure(kind string) *transport.ProtocolError {
	code, message := "INTERNAL", "ad hoc enrollment unavailable"
	switch kind {
	case "adhoc_enrollment_invalid_argument":
		code, message = "INVALID_PARAMS", "specify an absolute existing --root; --db and WEFT_DB are not supported"
	case "adhoc_enrollment_missing":
		code, message = "NOT_FOUND", "no enrolled ad hoc issuer"
	case adhoclease.EnrollmentAuthorityRootMismatchKind:
		code, message = "CONFLICT", "the selected authority root differs from the one recorded for this source. Set WEFT_ADHOC_AUTHORITY_ROOT to the original private authority directory and retry enrollment"
	case "adhoc_enrollment_recovery_required":
		code, message = "CONFLICT", "ad hoc enrollment requires separate recovery"
	case "adhoc_enrollment_filesystem_busy":
		code, message = "CONFLICT", "ad hoc enrollment filesystem reservation is busy; retry enrollment"
	case "adhoc_enrollment_preparation_busy":
		code, message = "CONFLICT", "ad hoc enrollment preparation is busy; retry enrollment"
	}
	return daemonproto.ErrorWithKind(code, message, kind)
}

func safeEnrollmentError(err error) *transport.ProtocolError {
	return safeEnrollmentErrorAtRoot(err, "")
}

func safeEnrollmentErrorAtRoot(err error, root string) *transport.ProtocolError {
	var mode *adhoclease.JournalModeError
	if errors.As(err, &mode) {
		return journalModeRefusal(mode)
	}
	var typed interface{ ErrorKind() string }
	if errors.As(err, &typed) {
		kind := typed.ErrorKind()
		switch kind {
		case "adhoc_enrollment_invalid_argument", "adhoc_enrollment_missing", "adhoc_enrollment_unavailable", "adhoc_enrollment_preparation_busy", "adhoc_enrollment_filesystem_busy", adhoclease.EnrollmentAuthorityRootMismatchKind:
			return enrollmentFailure(kind)
		case "adhoc_enrollment_recovery_required", "adhoc_issuer_context_missing", "adhoc_issuer_context_recovery_required":
			state := "inconsistent witness"
			var found interface{ EnrollmentState() string }
			if errors.As(err, &found) {
				switch value := found.EnrollmentState(); value {
				case "ENROLLING", "PREPARED":
					state = value
				}
			}
			source := "<absolute-source-root>"
			if root != "" {
				source = "'" + strings.ReplaceAll(root, "'", "'\\''") + "'"
			}
			public := enrollmentFailure("adhoc_enrollment_recovery_required")
			public.Message = fmt.Sprintf("ad hoc enrollment found %s; recover with: weft tasks dispatch --placement adhoc --root %s --executor <engine> --prompt 'Recover ad hoc issuer enrollment'; then rerun enroll (normal plugin, Git and engine prerequisites apply)", state, source)
			return public
		case "adhoc_reference_bootstrap_required":
			return daemonproto.ErrorWithKind("CONFLICT", "configure WEFT_ADHOC_AUTHORITY_ROOT outside source and runtime", kind)
		case "adhoc_reference_journal_rollback", "adhoc_reference_scope_mismatch", "adhoc_reference_recovery_required", "adhoc_reference_legacy_recovery_required", "adhoc_issuer_authority_absent", "adhoc_issuer_authority_unsafe":
			return daemonproto.AdhocReferenceFailure(kind)
		}
	}
	return enrollmentFailure("adhoc_enrollment_unavailable")
}

func journalModeRefusal(err *adhoclease.JournalModeError) *transport.ProtocolError {
	return daemonproto.ErrorWithKind("CONFLICT", err.Error(), err.ErrorKind())
}

func runAdhocEnroll(cmd *cobra.Command, _ []string, inputs runtimepath.Inputs) error {
	requested, _ := cmd.Flags().GetString("root")
	root, journal, err := resolveAdhocJournal(requested)
	if err != nil {
		return err
	}
	layout, err := inputs.Layout()
	if err != nil {
		return &issuerContextCommandError{public: safeEnrollmentError(err), cause: err}
	}
	if err = validateIssuerJournalScope(journal); err != nil {
		return &issuerContextCommandError{public: safeEnrollmentError(err), cause: err}
	}
	// Reject invalid placement without creating tracking or authority state.
	// The owner repeats this pure predicate before its own effects.
	parent, err := inputs.CandidateAuthorityRoot()
	if err == nil {
		err = adhoclease.ValidateIssuerPlacement(adhoclease.Config{Path: journal, Layout: layout, IssuerDirectory: parent})
	}
	if err != nil {
		return &issuerContextCommandError{public: safeEnrollmentError(err), cause: err}
	}
	closeScope, scopeErr := maintenanceCommandScope(cmd, root, "enrollment", inputs)
	if scopeErr != nil {
		return scopeErr
	}
	defer closeScope()
	rotate, _ := cmd.Flags().GetBool("rotate")
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	defer cancel()
	value, err := admissionstore.New(journal).EnrollAdhocAuthority(ctx, layout, inputs, rotate)
	if err != nil {
		return &issuerContextCommandError{public: safeEnrollmentError(err), cause: err}
	}
	result := struct {
		Version     int    `json:"version"`
		SourceRoot  string `json:"source_root"`
		IssuerID    string `json:"issuer_id"`
		IssuerEpoch string `json:"issuer_epoch"`
	}{1, root, value.IssuerID, value.IssuerEpoch}
	jsonMode, _ := cmd.Flags().GetBool("json")
	if jsonMode {
		err = json.NewEncoder(cmd.OutOrStdout()).Encode(result)
	} else {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Root: %s\nIssuer: %s\nIssuer epoch: %s\n", root, value.IssuerID, value.IssuerEpoch)
	}
	if err != nil {
		return &issuerContextCommandError{public: enrollmentFailure("adhoc_enrollment_unavailable"), cause: err}
	}
	return nil
}
