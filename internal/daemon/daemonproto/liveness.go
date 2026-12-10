package daemonproto

import "time"

// MethodWorkerLiveness is the neutral daemon-component method the host uses to
// ask whether any worker consumer has recently pulsed for a project root. It
// carries no domain vocabulary: the request names a project root, the result
// carries the last pulse.
//
// It is deliberately NOT part of the plugin.yaml `daemon.config.actions` list
// (nor is worker_heartbeat): routing is per-COMPONENT, not per-method —
// ComponentRouter.RouteDaemon resolves the active owner of the "daemon"
// component and sends the frame; the actions list is a capability label, not a
// dispatch gate.
const MethodWorkerLiveness = "worker_liveness"

// MethodWorkerDeregister is the neutral daemon-component method a worker sends
// when it shuts down CLEANLY (core/worker calls its lifecycle's Close only at
// "drain complete", after the heartbeat goroutine has been stopped and waited
// for). It carries no params: the plugin knows which worker is registered, so
// there is no identity on the wire to spoof or forget.
//
// It exists because liveness is otherwise only an AGE: without a deregister a
// stopped or exited worker keeps looking alive until the host's staleness
// threshold (DispatchConsumerStaleAfter, 10m) elapses, so a redispatch in that
// window is accepted with nothing left to drain the task queue. A crash cannot
// send this and falls back to the threshold by design.
const MethodWorkerDeregister = "worker_deregister"

// WorkerLivenessParams is the worker_liveness request: the project root whose
// consumer liveness the caller wants to know about.
type WorkerLivenessParams struct {
	ProjectRoot string `json:"project_root"`
}

// WorkerLivenessResult is the worker_liveness response.
//
// Found distinguishes "a pulse exists" from "nothing has ever been recorded",
// and LastSeen is a pointer so an absent pulse cannot be misread as a pulse at
// the zero time — the caller must fail closed on "no pulse", and a zero-value
// time.Duration-style read would look like an infinitely old pulse only by
// accident of comparison direction. When Found is false, LastSeen is nil.
type WorkerLivenessResult struct {
	ProjectRoot string `json:"project_root"`
	// WorkerID is the worker id recorded on the row at its LAST pulse — a worker
	// id, not a process PID, so a takeover by another worker replaces it. It is
	// empty when Found is false. It is additive and omitempty, so an older
	// host/plugin pair that does not carry the field is unaffected.
	WorkerID string     `json:"worker_id,omitempty"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
	Found    bool       `json:"found"`
}
