package pluginserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type processHoldRetainedKey struct{}
type processHoldDigestKey struct{}

func processDrainDigest(raw json.RawMessage) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (b *daemonWorkerBackend) retainTerminalProcessDrain(ctx context.Context, id string, d *public.ProcessDrain) (context.Context, error) {
	noEngineLaunch := isNoEngineLaunchProof(d)
	// Ruling A preserves undeclared settlement, even after capture eviction.
	if !b.processDrainDeclared {
		if noEngineLaunch {
			return ctx, public.Error(public.CodeInvalidParams, "pre-launch process drain settlement is unavailable")
		}
		return ctx, nil
	}
	b.mu.Lock()
	capture, ok := b.executions[id]
	b.mu.Unlock()
	if id == "" || !ok {
		return ctx, public.Error(public.CodeInvalidParams, "unknown process custody binding")
	}
	digest, _ := ctx.Value(processHoldDigestKey{}).(string)
	held, err := b.retainProcessDrain(ctx, b.store, capture, d, digest, false)
	if noEngineLaunch && errors.Is(err, storage.ErrProcessHoldConflict) {
		err = retainMutationCause(public.ErrorWithKind("CONFLICT", "pre-launch process drain proof conflicts with the captured acquisition", public.ErrorKindProcessHoldConflict), err)
	}
	return context.WithValue(ctx, processHoldRetainedKey{}, held), err
}

func isNoEngineLaunchProof(d *public.ProcessDrain) bool {
	return d != nil && d.State == "proven_drained" && d.Reason == executor.DrainReasonNoEngineLaunch
}

func (b *daemonWorkerBackend) retainProcessDrain(ctx context.Context, tx storage.Store, capture workerExecution, d *public.ProcessDrain, digest string, loss bool) (bool, error) {
	fixed := b.requestBinding(ctx)
	noEngineLaunch := !loss && isNoEngineLaunchProof(d)
	// The immutable grant flag is authoritative even after the serving manifest
	// changes; it is never inferred from any worker-provided label or evidence.
	reader, ok := tx.(storage.ProcessHoldReader)
	if !ok {
		return false, errors.New("process custody requires native transaction")
	}
	holds, err := reader.ListProcessHolds(ctx)
	if err != nil {
		return false, err
	}
	for _, h := range holds {
		if h.QueueID == capture.rowID && h.RunID == capture.binding.Run.RunID && h.Attempt == capture.binding.Run.Attempt && h.Lease == capture.binding.Lease {
			if h.TaskID != capture.binding.TaskID || h.WorkerID != capture.workerID || h.Root != capture.root || h.SessionID != capture.sessionID {
				return false, storage.ErrProcessHoldFence
			}
			if h.ExecutionID != "" && h.ExecutionID != capture.binding.ExecutionID {
				return false, storage.ErrProcessHoldFence
			}
			if noEngineLaunch || h.ReportDigest != "" && digest != h.ReportDigest {
				return false, storage.ErrProcessHoldConflict
			}
			return h.CapacityState == "held", nil
		}
	}
	required, err := fixed.leaser.ProcessDrainRequired(ctx, tx, capture.storageRef)
	if err != nil {
		return false, err
	}
	if noEngineLaunch {
		if !required || !b.noEngineLaunchDeclared {
			return false, public.Error(public.CodeInvalidParams, "pre-launch process drain settlement is unavailable")
		}
		return false, fixed.leaser.VerifyNoProcessLaunch(ctx, tx, capture.storageRef)
	}
	if !required {
		return false, nil
	}
	if !loss && d != nil && d.State == "proven_drained" {
		return false, nil
	}
	drain := public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "unavailable"}
	if d != nil {
		drain = *d
	}
	h := storage.ProcessHold{WorkerID: capture.workerID, Root: capture.root, QueueID: capture.rowID, TaskID: capture.binding.TaskID, RunID: capture.binding.Run.RunID, Attempt: capture.binding.Run.Attempt, ExecutionID: capture.binding.ExecutionID, Lease: capture.binding.Lease, SessionID: capture.sessionID, MaterialRoot: capture.root, HeldAt: time.Now().UTC(), Drain: drain, ReportDigest: digest}
	if loss && d != nil && d.State == "proven_drained" {
		return fixed.leaser.SettleInitialProcessLossProof(ctx, tx, h, *d)
	}
	return fixed.leaser.RetainProcessHold(ctx, tx, h)
}
