package transport

import "time"

// A declared gate runs inside a request with separate time for transport
// admission and for delivering a drained result. Neither extends authority.
const (
	MaxGateEvaluation      = 75 * time.Minute
	GateAdmissionAllowance = time.Minute
	RequestGrace           = time.Minute
	GateAdmissionBusy      = "gate_admission_busy"
	GateDrainUnconfirmed   = "gate_drain_unconfirmed"
)

// GateRequestLimit reserves admission and response time outside a validated evaluation.
func GateRequestLimit(evaluation time.Duration) time.Duration {
	return evaluation + GateAdmissionAllowance + RequestGrace
}
