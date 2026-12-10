package weftlocal

import (
	"context"
	"path/filepath"
	"strings"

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
