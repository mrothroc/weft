package daemonproto

// ValidateDispatchSettlementReservation validates only the additional claim
// metadata; the existing operation decoder still owns the v1 envelope.
func ValidateDispatchSettlementReservation(p WorkSessionReserveParams) error {
	if p.Begin.ExecutionSource != "redispatch" {
		return nil
	}
	m := p.Begin.Metadata
	if m["settlement_contract"] != DispatchSettlementContract || !ValidLifecycleID(m["escalation_id"]) || !ValidLifecycleID(m["escalation_revision"]) {
		return LifecycleInvalid("settlement_reservation")
	}
	return nil
}
