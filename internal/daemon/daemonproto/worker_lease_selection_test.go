package daemonproto

import (
	"strings"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func TestSelectedLeaseSharedRequestDecoder(t *testing.T) {
	host := recoveryHostFixture()
	lease := contractLease()
	public.CaptureWorkerLeaseSelection(&lease, 1, host)
	req := public.WorkerLeaseParams{RunContractVersion: lease.RunContractVersion, ProcessDrainVersion: 1, ProcessHost: host}
	raw := recoveryEnvelopeJSON(t, lease)
	if _, err := public.DecodeWorkerLeaseForRequest(raw, req); err != nil {
		t.Fatal(err)
	}
	req.ProcessHost.BootID = req.ProcessHost.ScopeID
	if _, err := public.DecodeWorkerLeaseForRequest(raw, req); err == nil || !strings.Contains(err.Error(), "process recovery lease echo mismatch") {
		t.Fatal("lost echo refusal", err)
	}
	if _, err := public.DecodeWorkerLeaseForRequest(raw, nil); err == nil {
		t.Fatal("lost selected request type refusal")
	}
	if _, err := public.DecodeWorkerLeaseForRequest([]byte(`{"lease_token":"partial"}`), req); err == nil || !strings.Contains(err.Error(), "worker_lease result missing task_id") {
		t.Fatal("selection obscured malformed result", err)
	}
	if _, err := public.DecodeWorkerLeaseForRequest([]byte(`{}`), req); err != nil {
		t.Fatal("no-work response changed", err)
	}
	req.ProcessHost = host
	req.RunContractVersion = 0
	if _, err := public.DecodeWorkerLeaseForRequest(raw, req); err == nil || !strings.Contains(err.Error(), "exceeds negotiated run contract") {
		t.Fatal("lost run contract bound", err)
	}
}
