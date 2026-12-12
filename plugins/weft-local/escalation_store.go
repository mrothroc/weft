package weftlocal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/internal/escalationoutbox"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// escalationStore is the task and interchange handlers' complete consumer
// surface. Creation by the worker remains independent of this consumer adapter.
type escalationStore interface {
	escalation.EscalationProvider
	ListAllEscalationsLimited(context.Context, int) ([]*escalation.Escalation, error)
}

// initEscalationStore performs no I/O. The fixed operator root deliberately does
// not follow the worker's mutable lease root or the selected SDLC database path.
func (p *Plugin) initEscalationStore() {
	if p.escStore != nil || strings.TrimSpace(p.projectRoot) == "" {
		return
	}
	p.ownedEscStore = escalation.NewLazyStore(filepath.Join(p.projectRoot, storepaths.DirName, storepaths.DaemonDBFileName))
	p.escStore = p.ownedEscStore
}

var _ escalationStore = (*escalation.Store)(nil)
var _ escalationStore = (*escalation.LazyStore)(nil)

var _ escalationStore = (*sqlite.DecisionContextStore)(nil)

// A native task owner must not accidentally retain an independently configured
// legacy reader or writer. Reject partial composition before opening any store.
func (p *Plugin) validateNativeDecisionComposition() error {
	native, nativeStore := p.store.(*sqlite.DecisionContextStore)
	consumer, nativeConsumer := p.escStore.(*sqlite.DecisionContextStore)
	if p.nativeDecisions != nativeStore || (p.nativeDecisions && (!nativeConsumer || native != consumer)) {
		return &ProtocolError{Code: "FAILED_PRECONDITION", Message: "native decision composition requires one provider owner"}
	}
	return nil
}

// PendingEscalations recovers committed intents before reading the local inbox.
func (p *Plugin) PendingEscalations(ctx context.Context, task string) (pending []*escalation.Escalation, failure error) {
	ctx, cancel := escalation.WithInboxBudget(ctx)
	defer cancel()
	defer func() {
		if failure != nil {
			pending = nil
			if busy := InboxBusyProtocol(failure); busy != nil {
				failure = busy
			}
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, escalation.InboxAcquisitionError(ctx, escalation.InboxStore, err, false)
	}
	if p.escStore == nil {
		return []*escalation.Escalation{}, nil
	}
	if p.ownedEscStore == nil {
		rows, err := p.escStore.ListPendingEscalations(ctx)
		return filterPendingEscalations(rows, task), err
	}

	root, err := filepath.EvalSymlinks(p.projectRoot)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(root, storepaths.DirName, storepaths.DaemonDBFileName)
	var inbox *escalation.Store
	defer func() {
		if inbox != nil {
			_ = inbox.Close()
		}
	}()
	if outbox, ok := p.store.(storage.EscalationOutboxStore); ok {
		err = escalationoutbox.Visit(ctx, outbox, func(intent storage.PendingEscalation) error {
			if task != "" && intent.TaskID != task {
				return nil
			}
			// Producers store a canonical root. Resolve historical aliases too.
			if intent.ProjectRoot != root {
				physical, err := filepath.EvalSymlinks(intent.ProjectRoot)
				if err != nil || physical != root {
					return nil
				}
			}
			if inbox == nil {
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					return err
				}
				var err error
				inbox, err = escalation.OpenInbox(ctx, path, true)
				if err != nil {
					return err
				}
			}
			return escalationoutbox.Deliver(ctx, outbox, intent, inbox)
		})
		if err != nil {
			return nil, err
		}
	}
	if inbox == nil {
		if _, err := os.Stat(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return []*escalation.Escalation{}, nil
			}
			return nil, err
		}
		inbox, err = escalation.OpenInbox(ctx, path, false)
		if err != nil {
			if _, statErr := os.Stat(path); errors.Is(statErr, os.ErrNotExist) && ctx.Err() == nil {
				return []*escalation.Escalation{}, nil
			}
			return nil, err
		}
	}
	rows, err := inbox.ListPendingEscalations(ctx)
	return filterPendingEscalations(rows, task), err
}

func filterPendingEscalations(rows []*escalation.Escalation, task string) []*escalation.Escalation {
	pending := make([]*escalation.Escalation, 0, len(rows))
	for _, row := range rows {
		if task == "" || row.TaskID == task {
			pending = append(pending, row)
		}
	}
	return pending
}
