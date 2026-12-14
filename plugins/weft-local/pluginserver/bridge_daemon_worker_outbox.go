package pluginserver

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"wefthq.dev/weft/core/executor"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/escalationoutbox"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

const workerPauseIDKey = storage.EscalationPauseIDKey

// escalationReporter freezes the owner/root/service together. Its updater and
// creator belong to this request, so concurrent reports never share payloads.
func (b *daemonWorkerBackend) escalationReporter(taskID string, evt executor.EscalationEvent) (*scheduler.LocalTaskSource, executor.EscalationEvent, error) {
	return b.escalationReporterFor(b.snapshotBinding(), taskID, evt)
}

func (b *daemonWorkerBackend) escalationReporterFor(fixed *workerBinding, taskID string, evt executor.EscalationEvent) (*scheduler.LocalTaskSource, executor.EscalationEvent, error) {
	root, owner, svc := fixed.root, fixed.workerID, fixed.taskSvc
	deliveryStore := b.store
	if b.deliveryStore != nil {
		deliveryStore = b.deliveryStore
	}
	outbox, ok := deliveryStore.(storage.EscalationOutboxStore)
	if !ok {
		return nil, evt, fmt.Errorf("worker escalation requires an outbox store")
	}
	evt, pending, err := storage.FreezeEscalationIntent(taskID, root, rand.Text(), evt, time.Now().UTC())
	if err != nil {
		return nil, evt, err
	}
	creator := &workerEscalationCreator{root: root, outbox: outbox, pending: pending, transactionStore: b.store, deliveryError: b.deliveryError}
	if b.deliveryStore != nil {
		creator.deliveryOutbox, _ = b.deliveryStore.(storage.EscalationOutboxStore)
	}
	reporter := scheduler.NewLocalTaskSource(newTaskClaimAdapter(svc, fixedOwner, owner, "worker released local queue task"),
		&workerUpdater{taskSvc: svc, workerID: owner, pending: pending}, creator)
	reporter.SetEventPublisher(workerEventPublisher(b.store, root))
	return reporter, evt, nil
}

// reconcileWorkerEscalations runs before the lazy backend publishes success.
// Per-record failures remain pending for the next start, without blocking work.
// A non-deadline LIST failure still fails construction: the SDLC store itself
// is unavailable, preserving the storage-init contract.
func (b *daemonWorkerBackend) reconcileWorkerEscalations() error {
	return reconcileEscalations(b.store)
}
func reconcileEscalations(store storage.Store) error {
	outbox, ok := store.(storage.EscalationOutboxStore)
	if !ok {
		return fmt.Errorf("local daemon worker requires an escalation outbox store")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	err := visitPendingEscalations(ctx, outbox, func(p storage.PendingEscalation) error {
		if err := deliverWorkerEscalation(ctx, outbox, p); err != nil {
			logEscalationRecoveryFailure(p, err)
			if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
			logEscalationRecoveryFailure(storage.PendingEscalation{}, err)
			return nil
		}
		return fmt.Errorf("list pending escalations: %w", err)
	}
	return nil
}

// One paginated outbox reader serves startup recovery and an acknowledged
// scheduler terminal receipt. Delivery remains in the existing outbox owner.
func visitPendingEscalations(ctx context.Context, outbox storage.EscalationOutboxStore, visit func(storage.PendingEscalation) error) error {
	return escalationoutbox.Visit(ctx, outbox, visit)
}

func logEscalationRecoveryFailure(p storage.PendingEscalation, err error) {
	slog.Error("worker escalation recovery failed; pending intents retained for next startup",
		"reason", "escalation_recovery_failed", "pause_id", p.PauseID,
		"task_id", p.TaskID, "project_root", p.ProjectRoot, "error", err)
}

// deliverWorkerEscalation opens/migrates daemon.db BEFORE the SDLC writer lock.
// This private creator is never rebound; its handle stays alive through delivery.
func deliverWorkerEscalation(ctx context.Context, outbox storage.EscalationOutboxStore, p storage.PendingEscalation) (retErr error) {
	ctx, cancel := daemonesc.WithInboxBudget(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return daemonesc.InboxAcquisitionError(ctx, daemonesc.InboxStore, err, false)
	}
	if _, err := pendingEscalationRecord(p); err != nil {
		return err
	}
	// Do not recreate a deleted project just to deliver its historical intent.
	info, err := os.Stat(p.ProjectRoot)
	if err != nil {
		return fmt.Errorf("stat escalation project root: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("escalation project root is not a directory: %s", p.ProjectRoot)
	}
	creator := &workerEscalationCreator{root: p.ProjectRoot}
	creator.mu.Lock()
	defer creator.mu.Unlock()
	store, err := creator.ensureStoreLocked(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err := store.Close(); err != nil && retErr == nil {
			retErr = fmt.Errorf("close escalation store: %w", err)
		}
	}()
	return escalationoutbox.Deliver(ctx, outbox, p, store)
}

func pendingEscalationRecord(p storage.PendingEscalation) (*daemonesc.Escalation, error) {
	return escalationoutbox.Record(p)
}
