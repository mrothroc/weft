package pluginruntime

import (
	"context"
	"sync"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/provenance"
)

type protocolProvenanceReporter struct {
	router *plugin.ComponentRouter

	mu                sync.Mutex
	policyOwner       string
	policyOwnerLoaded bool
}

// NewProtocolProvenanceReporter returns a ProvenanceReporter backed by the
// active plugin's daemon active_provenance method.
func NewProtocolProvenanceReporter(router *plugin.ComponentRouter) provenance.ProvenanceReporter {
	if router == nil {
		return nil
	}
	return &protocolProvenanceReporter{router: router}
}

func (p *protocolProvenanceReporter) ActiveProvenance(ctx context.Context, repoRoot string) ([]provenance.ProvenanceStatus, error) {
	var out daemon.ActiveProvenanceResult
	if err := routeDaemon(ctx, p.router, daemon.MethodActiveProvenance, daemon.ActiveProvenanceParams{RepoRoot: repoRoot}, &out); err != nil {
		return nil, err
	}
	p.cachePolicyOwner(out.PolicyOwner)
	return out.Statuses, nil
}

func (p *protocolProvenanceReporter) PolicyOwner() string {
	p.mu.Lock()
	if p.policyOwnerLoaded {
		owner := p.policyOwner
		p.mu.Unlock()
		return owner
	}
	p.mu.Unlock()

	var out daemon.ActiveProvenanceResult
	if err := routeDaemon(context.Background(), p.router, daemon.MethodActiveProvenance, daemon.ActiveProvenanceParams{}, &out); err != nil {
		return ""
	}
	p.cachePolicyOwner(out.PolicyOwner)
	return out.PolicyOwner
}

func (p *protocolProvenanceReporter) cachePolicyOwner(owner string) {
	if owner == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.policyOwner = owner
	p.policyOwnerLoaded = true
}

var _ provenance.ProvenanceReporter = (*protocolProvenanceReporter)(nil)
