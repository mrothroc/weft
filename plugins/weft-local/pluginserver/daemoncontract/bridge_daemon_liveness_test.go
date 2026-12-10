package daemoncontract_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// These tests pin the plugin-side half of the dispatch-consumer liveness
// signal: a worker daemon that registers and heartbeats for a project root
// leaves a per-project pulse the host can read back, and an unknown root reads
// back as ABSENT rather than as an error or as a zero-time pulse.
//
// The distinction matters because the host fails closed on "cannot tell":
// a read error and a zero time must not both be indistinguishable from
// "present".

const livenessRootA = "/repo/liveness-a"
const livenessRootB = "/repo/liveness-b"

// TestWorkerRegister_RecordsProjectLiveness asserts the registration event
// itself writes the pulse — the first heartbeat is up to
// defaultWorkerHeartbeatInterval (30s) away, and a redispatch attempted inside
// that window must not see the consumer as absent.
func TestWorkerRegister_RecordsProjectLiveness(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	before := time.Now().UTC()
	reg := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"},
		WorkerID: "worker-liveness",
		Labels:   map[string]string{coreworker.ProjectRootLabel: livenessRootA},
	}})
	if reg.Error != nil {
		t.Fatalf("worker_register = %+v, want success", reg.Error)
	}
	after := time.Now().UTC()

	rec, err := h.Store.ReadWorkerLiveness(t.Context(), livenessRootA)
	if err != nil {
		t.Fatalf("ReadWorkerLiveness(%q) after register = %v; want a recorded pulse", livenessRootA, err)
	}
	if rec.WorkerID != "worker-liveness" {
		t.Errorf("pulse worker_id = %q, want %q", rec.WorkerID, "worker-liveness")
	}
	if rec.LastSeen.Before(before) || rec.LastSeen.After(after) {
		t.Errorf("pulse last_seen = %v, want within [%v, %v]", rec.LastSeen, before, after)
	}

	// The pulse is keyed by project root, so another root stays absent.
	if other, err := h.Store.ReadWorkerLiveness(t.Context(), livenessRootB); !errors.Is(err, sqlite.ErrWorkerLivenessNotFound) {
		t.Errorf("ReadWorkerLiveness(%q) = (%+v, %v); want ErrWorkerLivenessNotFound", livenessRootB, other, err)
	}
}

// TestWorkerHeartbeat_RefreshesProjectLiveness asserts the heartbeat advances
// the pulse, which is what makes the pulse an age (rather than a
// registration-time artifact) over a worker's lifetime.
//
// It rewinds the row to a stale timestamp instead of sleeping, so the
// assertion is deterministic: a stale pulse must be replaced by a pulse within
// the heartbeat call's own time window.
func TestWorkerHeartbeat_RefreshesProjectLiveness(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	reg := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"},
		WorkerID: "worker-liveness",
		Labels:   map[string]string{coreworker.ProjectRootLabel: livenessRootA},
	}})
	if reg.Error != nil {
		t.Fatalf("worker_register = %+v, want success", reg.Error)
	}

	// Rewind to a pulse from long ago: only a heartbeat that actually rewrites
	// the row can move it forward.
	stale := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := h.Store.UpsertWorkerLiveness(t.Context(), sqlite.WorkerLivenessRecord{
		ProjectRoot: livenessRootA,
		WorkerID:    "worker-liveness",
		LastSeen:    stale,
		UpdatedAt:   stale,
	}); err != nil {
		t.Fatalf("rewind pulse: %v", err)
	}

	before := time.Now().UTC()
	if hb := h.Call("worker_heartbeat", nil); hb.Error != nil {
		t.Fatalf("worker_heartbeat = %+v, want success", hb.Error)
	}
	after := time.Now().UTC()

	second, err := h.Store.ReadWorkerLiveness(t.Context(), livenessRootA)
	if err != nil {
		t.Fatalf("ReadWorkerLiveness after heartbeat = %v", err)
	}
	if second.LastSeen.Before(before) || second.LastSeen.After(after) {
		t.Errorf("pulse last_seen after heartbeat = %v, want within [%v, %v] (the stale pulse %v must be replaced)",
			second.LastSeen, before, after, stale)
	}
}

// TestWorkerLiveness_LocalReadReportsPulseAndAbsence exercises the neutral
// liveness read over the wire: a registered project reads back found=true with
// its last_seen, and a never-registered project reads back found=false with
// LastSeen nil — an absence, NOT an error and NOT a zero time that a caller
// could mistake for a present-but-ancient consumer.
func TestWorkerLiveness_LocalReadReportsPulseAndAbsence(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	reg := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"},
		WorkerID: "worker-liveness",
		Labels:   map[string]string{coreworker.ProjectRootLabel: livenessRootA},
	}})
	if reg.Error != nil {
		t.Fatalf("worker_register = %+v, want success", reg.Error)
	}

	presented := decodeLiveness(t, h.Call("worker_liveness", daemonproto.WorkerLivenessParams{ProjectRoot: livenessRootA}))
	if !presented.Found {
		t.Fatalf("worker_liveness for a registered root = %+v, want found=true", presented)
	}
	if presented.LastSeen == nil {
		t.Fatalf("worker_liveness for a registered root returned found=true with no last_seen: %+v", presented)
	}
	if presented.LastSeen.After(time.Now().UTC()) {
		t.Errorf("last_seen = %v is in the future", *presented.LastSeen)
	}
	// The wire result carries the LAST pulser's worker id — a worker id, not a
	// process PID — so the read can say which worker is draining the project
	// without a second lookup. It is empty when there is no row.
	if presented.WorkerID != "worker-liveness" {
		t.Errorf("worker_liveness worker_id = %q, want %q (the worker that pulsed)", presented.WorkerID, "worker-liveness")
	}

	absent := decodeLiveness(t, h.Call("worker_liveness", daemonproto.WorkerLivenessParams{ProjectRoot: "/repo/never-registered"}))
	if absent.Found {
		t.Errorf("worker_liveness for an unknown root = %+v, want found=false", absent)
	}
	if absent.WorkerID != "" {
		t.Errorf("worker_liveness for an unknown root returned worker_id = %q, want empty", absent.WorkerID)
	}
	if absent.LastSeen != nil {
		t.Errorf("worker_liveness for an unknown root returned last_seen = %v, want nil", *absent.LastSeen)
	}
}

func decodeLiveness(t *testing.T, resp transport.Response) daemonproto.WorkerLivenessResult {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("worker_liveness = %+v, want success", resp.Error)
	}
	var out daemonproto.WorkerLivenessResult
	if err := json.Unmarshal(servertest.MustResultBytes(t, resp), &out); err != nil {
		t.Fatalf("decode worker_liveness result: %v", err)
	}
	return out
}

// TestWorkerHeartbeat_BeforeRegisterRecordsNoPulse asserts a heartbeat that
// arrives before worker_register (e.g. after this plugin process restarted under
// a still-running worker) records nothing. Before registration the backend holds
// only the placeholder identity bound to the boot root; a pulse written then
// would be attributed to the placeholder and read as a live consumer. Recording
// nothing reads as an absent consumer instead, which fails closed for dispatch.
func TestWorkerHeartbeat_BeforeRegisterRecordsNoPulse(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	if hb := h.Call("worker_heartbeat", nil); hb.Error != nil {
		t.Fatalf("worker_heartbeat = %+v, want success", hb.Error)
	}

	if rec, err := h.Store.ReadWorkerLiveness(t.Context(), h.Root); !errors.Is(err, sqlite.ErrWorkerLivenessNotFound) {
		t.Fatalf("ReadWorkerLiveness(boot root) after a pre-register heartbeat = (%+v, %v); want ErrWorkerLivenessNotFound (no pulse before registration)", rec, err)
	}
}

// TestWorkerDeregister_ClearsPulseOnCleanShutdown is the AC2 plugin-side half:
// after register + heartbeat the project looks alive, and a clean shutdown
// (worker_deregister) must make the very next liveness read report found=false.
// That is the whole point of the method — a STOPPED worker must stop counting as
// a consumer immediately, rather than for the 10m staleness window.
func TestWorkerDeregister_ClearsPulseOnCleanShutdown(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	reg := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"},
		WorkerID: "worker-liveness",
		Labels:   map[string]string{coreworker.ProjectRootLabel: livenessRootA},
	}})
	if reg.Error != nil {
		t.Fatalf("worker_register = %+v, want success", reg.Error)
	}
	if hb := h.Call("worker_heartbeat", nil); hb.Error != nil {
		t.Fatalf("worker_heartbeat = %+v, want success", hb.Error)
	}
	if presented := decodeLiveness(t, h.Call("worker_liveness", daemonproto.WorkerLivenessParams{ProjectRoot: livenessRootA})); !presented.Found {
		t.Fatalf("worker_liveness before deregister = %+v, want found=true (register+heartbeat pulsed)", presented)
	}

	if dr := h.Call("worker_deregister", nil); dr.Error != nil {
		t.Fatalf("worker_deregister = %+v, want success", dr.Error)
	}

	gone := decodeLiveness(t, h.Call("worker_liveness", daemonproto.WorkerLivenessParams{ProjectRoot: livenessRootA}))
	if gone.Found {
		t.Errorf("worker_liveness after a clean shutdown = %+v, want found=false (the pulse must be cleared)", gone)
	}
	if gone.LastSeen != nil {
		t.Errorf("worker_liveness after shutdown returned last_seen = %v, want nil", *gone.LastSeen)
	}
}

// TestWorkerDeregister_KeepsAnotherWorkersPulse asserts deregistration is keyed
// by (project root, worker id): when a second worker has taken over a project,
// the first worker's shutdown must NOT erase the second's fresh pulse. Deleting
// by root alone would turn a live consumer into an absent one at exactly the
// moment a redispatch might be issued.
func TestWorkerDeregister_KeepsAnotherWorkersPulse(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	// The plugin backend holds ONE registered owner, so model the takeover at the
	// store level: the row belongs to worker-b, while the backend deregisters as
	// its own worker ("worker-liveness").
	reg := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"},
		WorkerID: "worker-liveness",
		Labels:   map[string]string{coreworker.ProjectRootLabel: livenessRootA},
	}})
	if reg.Error != nil {
		t.Fatalf("worker_register = %+v, want success", reg.Error)
	}
	if err := h.Store.UpsertWorkerLiveness(t.Context(), sqlite.WorkerLivenessRecord{
		ProjectRoot: livenessRootA,
		WorkerID:    "worker-b",
		LastSeen:    time.Now().UTC(),
	}); err != nil {
		t.Fatalf("takeover upsert: %v", err)
	}

	if dr := h.Call("worker_deregister", nil); dr.Error != nil {
		t.Fatalf("worker_deregister = %+v, want success", dr.Error)
	}

	rec, err := h.Store.ReadWorkerLiveness(t.Context(), livenessRootA)
	if err != nil {
		t.Fatalf("ReadWorkerLiveness after a non-owner deregister = %v; want worker-b's pulse to survive", err)
	}
	if rec.WorkerID != "worker-b" {
		t.Errorf("surviving pulse worker_id = %q, want %q", rec.WorkerID, "worker-b")
	}
}

// TestWorkerDeregister_BeforeRegisterIsNoOp asserts an unregistered backend
// deregisters nothing and answers OK. Before worker_register the backend holds
// only the placeholder identity; deleting "its" pulse then would be unattributable
// bookkeeping, and shutdown must not fail because of it.
func TestWorkerDeregister_BeforeRegisterIsNoOp(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	if dr := h.Call("worker_deregister", nil); dr.Error != nil {
		t.Fatalf("worker_deregister before register = %+v, want success (no-op)", dr.Error)
	}
	if rec, err := h.Store.ReadWorkerLiveness(t.Context(), h.Root); !errors.Is(err, sqlite.ErrWorkerLivenessNotFound) {
		t.Fatalf("ReadWorkerLiveness(boot root) after an unregistered deregister = (%+v, %v); want ErrWorkerLivenessNotFound", rec, err)
	}
}

// TestWorkerCrash_PulseStillReadsLive is the negative control for clean-shutdown
// deregistration: a worker that CRASHES never sends worker_deregister, so its
// last pulse must still read as present. The host then counts it live until the
// staleness threshold (pinned by internal/mcp's TestConsumerPulseStalenessBoundary);
// only a clean shutdown clears it early.
func TestWorkerCrash_PulseStillReadsLive(t *testing.T) {
	t.Parallel()
	h := servertest.NewWorkerHarness(t)

	reg := h.Call("worker_register", hostRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"},
		WorkerID: "worker-crashes",
		Labels:   map[string]string{coreworker.ProjectRootLabel: livenessRootA},
	}})
	if reg.Error != nil {
		t.Fatalf("worker_register = %+v, want success", reg.Error)
	}
	before := time.Now().UTC()
	if hb := h.Call("worker_heartbeat", nil); hb.Error != nil {
		t.Fatalf("worker_heartbeat = %+v, want success", hb.Error)
	}

	// The crash: the worker stops sending anything, and no worker_deregister
	// arrives. Nothing else may clear the pulse.
	stillLive := decodeLiveness(t, h.Call("worker_liveness", daemonproto.WorkerLivenessParams{ProjectRoot: livenessRootA}))
	if !stillLive.Found || stillLive.LastSeen == nil {
		t.Fatalf("worker_liveness after a crash (no deregister) = %+v, want found=true: a crash must fall back to the staleness threshold", stillLive)
	}
	if stillLive.LastSeen.Before(before) {
		t.Errorf("crashed worker's last_seen = %v, want its last heartbeat (at or after %v)", *stillLive.LastSeen, before)
	}
}
