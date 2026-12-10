package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

var adhocCmd = &cobra.Command{Use: "adhoc", Short: "Enroll host ad hoc authority and inspect provisioning context", PersistentPreRunE: func(*cobra.Command, []string) error { return nil }, PersistentPostRunE: func(*cobra.Command, []string) error { return nil }}
var issuerContextCmd = &cobra.Command{Use: "issuer-context", Short: "Export an existing public issuer context for operator provisioning", Args: validateIssuerContextArgs, RunE: unboundInvocation}

func init() {
	issuerContextCmd.Flags().String("plugin", "", "exact selected daemon plugin ID (required)")
	issuerContextCmd.Flags().String("root", "", "absolute source directory (required; resolved physically)")
	issuerContextCmd.Flags().Bool("json", false, "emit the closed public provisioning JSON object")
	issuerContextCmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &issuerContextCommandError{public: plugin.IssuerContextFailure("adhoc_issuer_context_invalid_argument"), cause: err}
	})
	adhocCmd.AddCommand(issuerContextCmd)
	rootCmd.AddCommand(adhocCmd)
}

func validateIssuerContextArgs(cmd *cobra.Command, args []string) error {
	if err := cobra.NoArgs(cmd, args); err != nil {
		return &issuerContextCommandError{public: plugin.IssuerContextFailure("adhoc_issuer_context_invalid_argument"), cause: err}
	}
	return nil
}

// issuerContextInvocation runs before ordinary CLI discovery or App boot. The
// static completion path also needs no proxy inventory/materialization.
func issuerContextInvocation(resolved commandResolution) bool {
	cmd := resolved.cmd
	if cmd == issuerContextCmd || cmd == adhocEnrollCmd || cmd == adhocEnableWALCmd || cmd == adhocCmd {
		return true
	}
	if resolved.err != nil || resolved.topName() != cobra.ShellCompRequestCmd || len(resolved.remaining) == 0 {
		return false
	}
	target := resolved.remaining
	if len(target) > 1 {
		// Completion interprets its last argument as the cursor, which may
		// hold an incomplete flag, value or command.
		target = target[:len(target)-1]
	}
	return resolveInvocation(rootCmd, target).top == adhocCmd
}

func runIssuerContext(cmd *cobra.Command, _ []string, inputs runtimepath.Inputs) error {
	return runIssuerContextWithExporter(cmd, inputs, exportIssuerContext)
}

func runIssuerContextWithExporter(cmd *cobra.Command, inputs runtimepath.Inputs, export func(context.Context, string, string, runtimepath.Inputs) (plugin.AdhocIssuerContext, error)) error {
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer slog.SetDefault(previous)
	id, _ := cmd.Flags().GetString("plugin")
	root, _ := cmd.Flags().GetString("root")
	if id == "" || !filepath.IsAbs(root) || explicitDBSelection() {
		return plugin.IssuerContextFailure("adhoc_issuer_context_invalid_argument")
	}
	physical, err := executor.CanonicalWorktreePath(root)
	if err != nil {
		return plugin.IssuerContextFailure("adhoc_issuer_context_invalid_argument")
	}
	root = filepath.FromSlash(physical)
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return plugin.IssuerContextFailure("adhoc_issuer_context_invalid_argument")
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	defer cancel()
	value, err := export(ctx, root, id, inputs)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return &issuerContextCommandError{public: safeIssuerContextError(err), cause: err}
	}
	jsonMode, _ := cmd.Flags().GetBool("json")
	if jsonMode {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		_, err = cmd.OutOrStdout().Write(append(raw, '\n'))
		return err
	}
	for keyID, key := range value.IssuerContext.Keys {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "Audience: %s\nNamespace: %s\nStore: %s\nPartition: %s\nRoot: %s\nIssuer: %s\nIssuer epoch: %s\nVerifier key ID: %s\nPublic key: %x\n", value.Audience, value.ProviderNamespace, value.StoreID, value.ProviderPartition, value.SourceRoot, key.IssuerID, key.IssuerEpoch, keyID, key.PublicKey)
	}
	return err
}

func exportIssuerContext(ctx context.Context, root, id string, inputs runtimepath.Inputs) (out plugin.AdhocIssuerContext, err error) {
	if err = ctx.Err(); err != nil {
		return out, err
	}
	journalPath := filepath.Join(root, storepaths.DirName, storepaths.DaemonDBFileName)
	// Refuse redirection before even the locator's read-only SQLite open can
	// create native companions beside a journal outside the physical source.
	if err = validateIssuerJournalScope(journalPath); err != nil {
		return out, err
	}

	session, err := plugin.OpenAdhocIssuerInspection(ctx, root, id, inputs, func(source string, cfg *config.Config, discovered []plugin.DiscoveredPlugin) coreplugin.ConfigSnapshot {
		return authconfig.BuildPluginConfigSnapshot(source, "", cfg, discovered)
	})
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, session.Close()) }()
	contract, err := session.Contract(ctx)
	if err != nil {
		return out, err
	}
	layout, err := inputs.Layout()
	if err != nil {
		return out, err
	}
	journal := admissionstore.New(journalPath)
	cfg, err := journal.ExistingAdhocConfig(ctx, layout, inputs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, admissionstore.ErrNotFound) {
			return out, daemonproto.ErrorWithKind("NOT_FOUND", "no enrolled ad hoc issuer context", "adhoc_issuer_context_missing")
		}
		return out, err
	}
	reader, err := adhoclease.OpenExistingIssuer(ctx, cfg)
	if err != nil {
		return out, err
	}
	out, err = plugin.BuildAdhocIssuerContext(ctx, reader, id, root, contract, "")
	err = errors.Join(err, reader.Close())
	if err != nil {
		return out, err
	}
	for _, key := range out.IssuerContext.Keys {
		if key.HistoryOnly {
			return out, plugin.IssuerContextFailure("adhoc_issuer_context_unavailable")
		}
	}
	return out, session.Validate()
}

func safeIssuerContextError(err error) *plugin.ProtocolError {
	var commandError *issuerContextCommandError
	if errors.As(err, &commandError) {
		return commandError.public
	}
	if plugin.IsDaemonRestartRequired(err) {
		return daemonproto.ErrorWithKind("CONFLICT", "provider selection changed; restart inspection", "daemon_restart_required")
	}
	var protocol *plugin.ProtocolError
	if errors.As(err, &protocol) {
		kind := protocol.ErrorKind()
		switch kind {
		case "adhoc_issuer_context_invalid_argument", "adhoc_issuer_context_plugin_unknown", "adhoc_issuer_context_plugin_inactive", "adhoc_issuer_context_unsupported", "adhoc_issuer_context_missing", "adhoc_issuer_context_recovery_required", "adhoc_issuer_context_inspection_unavailable", "adhoc_issuer_authority_absent", "adhoc_issuer_authority_unsafe", plugin.IssuerContextDeadlineExceededKind:
			return plugin.IssuerContextFailure(kind)
		}
		if kind == "adhoc_reference_bootstrap_required" {
			return daemonproto.ErrorWithKind("CONFLICT", "configure WEFT_ADHOC_AUTHORITY_ROOT outside source and runtime", kind)
		}
		if kind == "adhoc_reference_scope_mismatch" || kind == "adhoc_reference_journal_rollback" {
			return daemonproto.AdhocReferenceFailure(kind)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return plugin.IssuerContextFailure(plugin.IssuerContextDeadlineExceededKind)
	}
	return plugin.IssuerContextFailure("adhoc_issuer_context_unavailable")
}

type issuerContextCommandError struct {
	public *plugin.ProtocolError
	cause  error
}

func (e *issuerContextCommandError) Error() string     { return e.public.Error() }
func (e *issuerContextCommandError) Unwrap() error     { return e.cause }
func (e *issuerContextCommandError) ErrorKind() string { return e.public.ErrorKind() }
func (e *issuerContextCommandError) ErrorCode() string { return e.public.ErrorCode() }

func renderIssuerContextError(writer io.Writer, err error) error {
	return renderAdhocError(writer, safeIssuerContextError(err))
}

func renderAdhocError(writer io.Writer, public *plugin.ProtocolError) error {
	return json.NewEncoder(writer).Encode(struct {
		Error *plugin.ProtocolError `json:"error"`
	}{public})
}

func executeIssuerContext(selected *cobra.Command) {
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	// Cobra's hidden __complete command belongs directly to root, so it does
	// not inherit adhocCmd's hooks. This entire static entry needs no App.
	before, after := rootCmd.PersistentPreRunE, rootCmd.PersistentPostRunE
	rootCmd.PersistentPreRunE = func(*cobra.Command, []string) error { return nil }
	rootCmd.PersistentPostRunE = func(*cobra.Command, []string) error { return nil }
	enroll := selected == adhocEnrollCmd
	err := rootCmd.Execute()
	rootCmd.PersistentPreRunE, rootCmd.PersistentPostRunE = before, after
	if err != nil {
		if enroll {
			root, _ := adhocEnrollCmd.Flags().GetString("root")
			_ = renderAdhocError(os.Stderr, safeEnrollmentErrorAtRoot(err, root))
		} else {
			_ = renderIssuerContextError(os.Stderr, err)
		} // A broken stderr cannot be repaired by another diagnostic.
	}
	slog.SetDefault(previous)
	if err != nil {
		exitCLIProcess(1, false)
	}
}
