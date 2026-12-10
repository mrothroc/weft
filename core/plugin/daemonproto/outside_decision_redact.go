package daemonproto

// Formatting private protocol authority never prints its bearer or signed
// reference. JSON marshaling remains the explicit transport-only serialization.
func (OutsideDecisionAuthority) String() string {
	return "OutsideDecisionAuthority{credentials omitted}"
}
func (p OutsideDecisionAuthority) GoString() string { return p.String() }
func (OutsideDecisionWorkerAuthority) String() string {
	return "OutsideDecisionWorkerAuthority{credentials omitted}"
}
func (p OutsideDecisionWorkerAuthority) GoString() string { return p.String() }
func (OutsideDecisionAdhocAuthority) String() string {
	return "OutsideDecisionAdhocAuthority{credentials omitted}"
}
func (p OutsideDecisionAdhocAuthority) GoString() string { return p.String() }
