package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/receiptprovider"
)

type settlementAppTransport struct {
	plugin.Transport
	p *receiptprovider.Provider
}

func (p *settlementAppTransport) Send(ctx context.Context, r *plugin.Request) (*plugin.Response, error) {
	result, err := p.p.Invoke(ctx, r.Method, r.Params)
	if err != nil {
		return nil, err
	}
	return &plugin.Response{Type: plugin.TypeResponse, RequestID: r.RequestID, Result: result}, nil
}

type settlementRestart struct{}

func (*settlementRestart) Error() string               { return "daemon restart required" }
func (*settlementRestart) DaemonRestartRequired() bool { return true }

func TestRemoteEscalationBindingsSupportedAndCapturedFence(t *testing.T) {
	root := characterizationAppIsolation(t)
	pm, router, tr := bindingFixture(t, root, true)
	p, err := receiptprovider.OpenSettlement(filepath.Join(t.TempDir(), "documents.json"), daemonproto.DispatchPendingEscalation{ID: "remote-decision", TaskID: "task", Revision: "r1", Question: "question", Options: []string{}, Metadata: map[string]string{}, CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	owner, _ := pm.GetPlugin(tr.tag)
	owner.Transport = &settlementAppTransport{owner.Transport, p}
	bindings := resolveBindingFixture(t, root, router)
	remote, ok := bindings.Deps.EscalationProvider.(dispatch.RemoteSettlementProvider)
	if !ok {
		t.Fatal("remote settlement port hidden by owner guard")
	}
	rows, err := remote.PendingForTask(t.Context(), "task")
	if err != nil || len(rows) != 1 || rows[0].Escalation.ID != "remote-decision" {
		t.Fatal("remote owner not served", err)
	}
	var latch error
	check := func(string) error { return latch }
	guard := &guardedRemoteEscalations{guardedEscalations: &guardedEscalations{provider: mcp.NewProtocolEscalationProvider(p.Invoke, root), check: check}, remote: remote}
	backend, err := guard.Backend(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	latch = &settlementRestart{}
	if _, err = backend.Contract(t.Context()); !errors.Is(err, latch) {
		t.Fatal("captured backend masked restart latch", err)
	}
	if _, err = guard.PendingForTask(t.Context(), "task"); !errors.Is(err, latch) {
		t.Fatal("pending read masked restart latch", err)
	}
}
