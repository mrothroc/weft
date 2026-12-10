package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	host "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

type workerRecoverHoldPorts struct {
	resolve  func(context.Context) (workerRecoverHoldPorts, func(), error)
	Binding  plugin.ComponentBinding
	Identity func(context.Context) (public.ProcessHostIdentity, error)
	List     func(context.Context, host.WorkerListParams) (host.WorkerListResult, error)
	Apply    func(context.Context, public.WorkerProcessRecoveryApplyParams) (public.WorkerProcessRecoveryApplyResult, error)
	Census   func(context.Context, public.ProcessRecoveryRecord) ([]execproc.ProcessIdentity, error)
}

func newWorkerRecoverHoldCommand(ports workerRecoverHoldPorts) *cobra.Command {
	cmd := &cobra.Command{Use: "recover-hold HOLD_ID", Short: "Prove one retained process hold drained on its engine host", Args: func(_ *cobra.Command, args []string) error {
		if len(args) != 1 {
			return holdCLIError(2, "invalid_arguments", "recover-hold requires one hold identifier")
		}
		return nil
	}}
	cmd.Flags().String("expected-revision", "", "hold revision observed in worker list")
	cmd.Flags().String("request-id", "", "stable finish operation UUID")
	cmd.Flags().Bool("json", false, "emit the recovery receipt as JSON")
	cmd.SetFlagErrorFunc(func(*cobra.Command, error) error {
		return holdCLIError(2, "invalid_arguments", "invalid recover-hold flags")
	})
	cmd.RunE = func(cmd *cobra.Command, args []string) error { return runWorkerRecoverHold(cmd, args, ports) }
	return cmd
}

func recoveryCLIError(err error) *processHoldCLIError {
	var origin *processHoldCLIError
	if errors.As(err, &origin) {
		return origin
	}
	var protocol *plugin.ProtocolError
	if errors.As(err, &protocol) {
		switch protocol.ErrorKind() {
		case public.ErrorKindProcessHoldConflict:
			return holdCLIError(4, "process_hold_conflict", "process hold or operation revision changed")
		case public.ErrorKindProcessRecoveryOriginMismatch, public.ErrorKindProcessRecoveryOriginUnverifiable, public.ErrorKindProcessRecoveryOriginCaptureFailed:
			return recoveryOriginCLIError(protocol.ErrorKind())
		case public.ErrorKindMethodNotFound, "strict_json_upgrade_required":
			return holdCLIError(3, "process_recovery_unsupported", "provider does not support process recovery")
		case public.ErrorKindProcessRecoveryApplyFailed:
			return holdCLIError(1, "process_recovery_failed", "process recovery rolled back")
		}
	}
	return holdCLIError(6, "process_recovery_outcome_unknown", "process recovery outcome unknown; retry the same request id and intent")
}

func recoveryOriginCLIError(kind string) *processHoldCLIError {
	message := "engine host identity does not match the hold"
	switch kind {
	case public.ErrorKindProcessRecoveryOriginCaptureFailed:
		message = "native engine host identity unavailable"
	case public.ErrorKindProcessRecoveryOriginUnverifiable:
		message = "engine host identity derivation is incompatible with the hold"
	}
	return holdCLIError(5, kind, message)
}

func recoveryOriginRefusal(current, retained public.ProcessHostIdentity) *processHoldCLIError {
	if current.DerivationVersion != retained.DerivationVersion {
		return recoveryOriginCLIError(public.ErrorKindProcessRecoveryOriginUnverifiable)
	}
	if current != retained {
		return recoveryOriginCLIError(public.ErrorKindProcessRecoveryOriginMismatch)
	}
	return nil
}

func recoveryRecordDigest(record public.ProcessRecoveryRecord) (string, error) {
	raw, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return "", err
	}
	delete(fields, "digest")
	raw, err = json.Marshal(fields)
	if err != nil {
		return "", err
	}
	return public.DispatchRequestDigest(raw)
}

func runWorkerRecoverHold(cmd *cobra.Command, args []string, ports workerRecoverHoldPorts) error {
	jsonMode, _ := cmd.Flags().GetBool("json")
	operation, _ := cmd.Flags().GetString("request-id")
	if operation == "" {
		operation = uuid.NewString()
	}
	fail := func(e *processHoldCLIError) error {
		if jsonMode {
			body := struct {
				Error struct {
					Code      string `json:"code"`
					Message   string `json:"message"`
					Operation string `json:"operation_id,omitempty"`
				} `json:"error"`
			}{}
			body.Error.Code, body.Error.Message = e.code, e.message
			if id, err := uuid.Parse(operation); err == nil && id.String() == operation {
				body.Error.Operation = operation
			}
			_ = json.NewEncoder(cmd.OutOrStdout()).Encode(body)
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
		}
		return e
	}
	revisionRaw, _ := cmd.Flags().GetString("expected-revision")
	revision, err := strconv.ParseUint(revisionRaw, 10, 64)
	id, idErr := uuid.Parse(operation)
	if err != nil || revision == 0 || revision >= math.MaxInt64-2 || strconv.FormatUint(revision, 10) != revisionRaw || idErr != nil || id.String() != operation || len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return fail(holdCLIError(2, "invalid_arguments", "invalid process recovery intent"))
	}
	if ports.resolve != nil {
		resolved, cleanup, err := ports.resolve(cmd.Context())
		if err != nil {
			var known *processHoldCLIError
			if errors.As(err, &known) {
				return fail(known)
			}
			return fail(holdCLIError(1, "process_recovery_failed", "cannot resolve process recovery provider"))
		}
		if cleanup != nil {
			defer cleanup()
		}
		ports = resolved
	}
	declared := false
	for _, cap := range ports.Binding.Capabilities {
		if cap.Name == public.CapabilityProcessDrainRecovery {
			declared = true
		}
	}
	if !declared {
		return fail(holdCLIError(3, "process_recovery_unsupported", "provider does not support process recovery"))
	}
	if ports.Identity == nil || ports.Apply == nil || ports.List == nil || ports.Census == nil {
		return fail(holdCLIError(1, "process_recovery_failed", "process recovery ports unavailable"))
	}
	hostID, err := ports.Identity(cmd.Context())
	if err != nil {
		// A local capture failure carries procidentity's ordered source
		// diagnostic; show it verbatim. A malformed identity below keeps the
		// generic message.
		refusal := recoveryOriginCLIError(public.ErrorKindProcessRecoveryOriginCaptureFailed)
		refusal.message += ": " + err.Error()
		return fail(refusal)
	}
	raw, _ := json.Marshal(hostID)
	if _, err := public.DecodeProcessHostIdentity(raw); err != nil {
		return fail(recoveryOriginCLIError(public.ErrorKindProcessRecoveryOriginCaptureFailed))
	}
	beginID, err := public.ProcessRecoveryBeginOperationID(operation)
	if err != nil {
		return fail(holdCLIError(2, "invalid_arguments", "invalid finish operation id"))
	}
	base := public.WorkerProcessRecoveryApplyParams{Version: 1, HoldID: args[0], Host: hostID}
	check := func(r public.WorkerProcessRecoveryApplyResult, op string, rev uint64, action string) error {
		raw, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := public.DecodeWorkerProcessRecoveryApplyResult(raw); err != nil {
			return err
		}
		if r.OperationID != op || r.CensusID != beginID || r.HoldID != base.HoldID || r.ExpectedHoldRevision != rev || r.Action != action {
			return errors.New("recovery receipt selector mismatch")
		}
		if r.Observation != nil {
			if refusal := recoveryOriginRefusal(hostID, r.Observation.Host); refusal != nil {
				return refusal
			}
		}
		return nil
	}
	read := func(op string, rev uint64, action string) (public.WorkerProcessRecoveryApplyResult, bool, error) {
		p := base
		p.Action, p.OperationID, p.ExpectedHoldRevision = "read_receipt", op, rev
		r, err := ports.Apply(cmd.Context(), p)
		if err != nil {
			var protocol *plugin.ProtocolError
			if errors.As(err, &protocol) && protocol.ErrorKind() == public.ErrorKindProcessRecoveryReceiptNotFound {
				return r, false, nil
			}
			return r, false, err
		}
		if err := check(r, op, rev, action); err != nil {
			return r, false, err
		}
		if !r.Replayed {
			return r, false, errors.New("receipt read was not replayed")
		}
		return r, true, nil
	}
	emit := func(r public.WorkerProcessRecoveryApplyResult) error {
		if !jsonMode {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "hold=%s state=%s revision=%d->%d queue_effect=%s operation_id=%s replayed=%t\n", r.HoldID, r.State, r.ExpectedHoldRevision, r.ResultingHoldRevision, r.QueueEffect, r.OperationID, r.Replayed); err != nil {
				return holdCLIError(6, "process_recovery_outcome_unknown", "cannot write recovery receipt")
			}
		}
		if err := json.NewEncoder(cmd.OutOrStdout()).Encode(r); err != nil {
			return holdCLIError(6, "process_recovery_outcome_unknown", "cannot write recovery receipt")
		}
		if r.State != "proven_drained" {
			return holdCLIError(1, "process_recovery_ineligible", "process hold remains unproven")
		}
		return nil
	}
	if r, found, err := read(operation, revision+1, "finish_census"); err != nil {
		return fail(recoveryCLIError(err))
	} else if found {
		return emit(r)
	}
	if _, found, err := read(beginID, revision, "begin_census"); err != nil {
		return fail(recoveryCLIError(err))
	} else if found {
		return fail(holdCLIError(1, "process_recovery_ineligible", "prior census outcome unavailable; retained pending hold requires audited release"))
	}
	listing, err := ports.List(cmd.Context(), host.WorkerListParams{IncludeProcessDrains: true, IncludeProcessRecovery: true})
	if err != nil {
		return fail(holdCLIError(1, "process_recovery_failed", "cannot list process recovery evidence"))
	}
	raw, err = json.Marshal(listing)
	if err != nil {
		return fail(holdCLIError(1, "process_recovery_failed", "invalid recovery listing"))
	}
	listing, err = host.DecodeWorkerListResultForRecovery(raw)
	if err != nil {
		return fail(holdCLIError(1, "process_recovery_failed", "invalid recovery listing"))
	}
	var selected *public.WorkerProcessDrainStatus
	for _, worker := range listing.Workers {
		for _, status := range worker.ProcessDrains {
			if status.HoldID == base.HoldID {
				if selected != nil {
					return fail(holdCLIError(1, "process_recovery_ineligible", "ambiguous process hold"))
				}
				copy := status
				selected = &copy
			}
		}
	}
	if selected == nil || selected.State != "held_unknown" || selected.Provider != ports.Binding.Owner || selected.Recovery == nil || selected.PendingCensusID != "" {
		return fail(holdCLIError(1, "process_recovery_ineligible", "complete recoverable hold evidence unavailable"))
	}
	if selected.HoldRevision != revision {
		return fail(holdCLIError(4, "process_hold_conflict", "process hold revision changed"))
	}
	if refusal := recoveryOriginRefusal(hostID, selected.Recovery.Host); refusal != nil {
		return fail(refusal)
	}
	for _, launch := range selected.Recovery.Launches {
		if launch.Phase != "finished" || launch.Evidence == nil || !launch.Evidence.Joined && !launch.Evidence.NotStarted || launch.Uncertainty != "none" && launch.Uncertainty != "snapshot_unavailable" {
			return fail(holdCLIError(1, "process_recovery_ineligible", "launch history is not census-recoverable"))
		}
	}
	if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "recovery operation_id=%s\n", operation); err != nil {
		return fail(holdCLIError(1, "process_recovery_failed", "cannot record recovery operation id"))
	}
	p := base
	p.Action, p.OperationID, p.ExpectedHoldRevision, p.RecoveryDigest = "begin_census", beginID, revision, selected.Recovery.Digest
	begun, err := ports.Apply(cmd.Context(), p)
	if err != nil {
		return fail(recoveryCLIError(err))
	}
	if err := check(begun, beginID, revision, "begin_census"); err != nil {
		return fail(recoveryCLIError(err))
	}
	if begun.RecoveryDigest != p.RecoveryDigest {
		return fail(recoveryCLIError(errors.New("invalid begin receipt")))
	}
	if begun.Replayed {
		return fail(holdCLIError(1, "process_recovery_ineligible", "replayed census admission cannot sample again"))
	}
	rows, sampleErr := ports.Census(cmd.Context(), *selected.Recovery)
	var updated public.ProcessRecoveryRecord
	raw, _ = json.Marshal(selected.Recovery)
	if err := json.Unmarshal(raw, &updated); err != nil {
		return fail(recoveryCLIError(err))
	}
	drain := public.ProcessDrain{State: "proven_drained", Evidence: make([]execproc.ProcessEvidence, 0, len(updated.Launches))}
	for i := range updated.Launches {
		launch := &updated.Launches[i]
		facts := execproc.ProcessFinishFacts{Uncertainty: launch.Uncertainty, OutageCount: *launch.OutageCount}
		evidence, facts, _ := execproc.RecoverProcessEvidence(*launch.Evidence, facts, rows, sampleErr)
		launch.Evidence, launch.Uncertainty, launch.OutageCount = &evidence, facts.Uncertainty, &facts.OutageCount
		if !evidence.DrainKnown {
			drain.State = "unknown"
		}
	}
	sort.Slice(updated.Launches, func(i, j int) bool { return updated.Launches[i].Nonce < updated.Launches[j].Nonce })
	for _, launch := range updated.Launches {
		drain.Evidence = append(drain.Evidence, *launch.Evidence)
	}
	updated.Digest, err = recoveryRecordDigest(updated)
	if err != nil {
		return fail(recoveryCLIError(err))
	}
	p.Action, p.OperationID, p.ExpectedHoldRevision, p.CensusID, p.Observation, p.Drain = "finish_census", operation, revision+1, beginID, &updated, &drain
	r, err := ports.Apply(cmd.Context(), p)
	if err != nil {
		return fail(recoveryCLIError(err))
	}
	if err := check(r, operation, revision+1, "finish_census"); err != nil {
		return fail(recoveryCLIError(err))
	}
	if r.RecoveryDigest != p.RecoveryDigest {
		return fail(recoveryCLIError(errors.New("invalid finish receipt")))
	}
	if !r.Replayed && r.Observation.Digest != updated.Digest {
		return fail(recoveryCLIError(errors.New("finish receipt proof mismatch")))
	}
	return emit(r)
}
