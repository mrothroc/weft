package escalationoutbox

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"

	"wefthq.dev/weft/core/executor"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func Visit(ctx context.Context, outbox storage.EscalationOutboxStore, visit func(storage.PendingEscalation) error) error {
	after := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rows, err := outbox.ListPendingEscalations(ctx, after, 100)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, p := range rows {
			if err := visit(p); err != nil {
				return err
			}
			after = p.PauseID
		}
	}
}

// Deliver projects one immutable intent into an already-open inbox.
func Deliver(ctx context.Context, outbox storage.EscalationOutboxStore, p storage.PendingEscalation, store *daemonesc.Store) error {
	return outbox.DeliverPendingEscalation(ctx, p.PauseID, func(stored storage.PendingEscalation) error {
		// The immutable identity also guards the root selected before the lock.
		if !reflect.DeepEqual(p, stored) {
			return fmt.Errorf("pending escalation changed before delivery: %s", p.PauseID)
		}
		want, err := Record(stored)
		if err != nil {
			return err
		}
		rows, err := store.ListAllEscalations(ctx)
		if err != nil {
			return err
		}
		matches := 0
		for _, row := range rows {
			if row.Metadata[storage.EscalationPauseIDKey] != stored.PauseID {
				continue
			}
			matches++
			if !samePendingEscalation(row, want) {
				return fmt.Errorf("conflicting daemon escalation for pause %s", stored.PauseID)
			}
		}
		if matches > 1 {
			return fmt.Errorf("multiple daemon escalations for pause %s", stored.PauseID)
		}
		if matches == 1 {
			return nil
		}
		_, err = store.CreateEscalation(ctx, want)
		return err
	})
}

func Record(p storage.PendingEscalation) (*daemonesc.Escalation, error) {
	if p.PayloadVersion != 1 || p.PauseID == "" || p.TaskID == "" || !filepath.IsAbs(p.ProjectRoot) {
		return nil, fmt.Errorf("invalid pending escalation identity/version for %s", p.PauseID)
	}
	var evt executor.EscalationEvent
	if err := json.Unmarshal(p.EventJSON, &evt); err != nil {
		return nil, fmt.Errorf("decode pending escalation %s: %w", p.PauseID, err)
	}
	if evt.TaskID != p.TaskID || evt.Metadata[storage.EscalationPauseIDKey] != p.PauseID {
		return nil, fmt.Errorf("pending escalation payload identity mismatch for %s", p.PauseID)
	}
	question, options := scheduler.EscalationQuestionOptions(evt)
	return &daemonesc.Escalation{TaskID: p.TaskID, Question: question, Options: options, Metadata: evt.Metadata, WorktreePath: evt.Metadata["worktree_path"]}, nil
}

func samePendingEscalation(a, b *daemonesc.Escalation) bool {
	return a.TaskID == b.TaskID && a.Question == b.Question && reflect.DeepEqual(a.Options, b.Options) && reflect.DeepEqual(a.Metadata, b.Metadata) && a.WorktreePath == b.WorktreePath && a.ExecutorName == b.ExecutorName && a.ContextSummary == b.ContextSummary
}
