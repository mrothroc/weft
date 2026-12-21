// Package recoverbindingflags defines the `weft adhoc recover-binding` flags once,
// for the command and for the runner contract's generated flag reference.
package recoverbindingflags

// Flag is one recover-binding flag. Bool flags take no value.
type Flag struct {
	Name     string
	Usage    string
	Required bool
	Bool     bool
}

// Flags are registered in this order.
var Flags = []Flag{
	{Name: "root", Usage: "absolute original source checkout", Required: true},
	{Name: "expected-record", Usage: "binding record digest from workspace recovery-list", Required: true},
	{Name: "reason", Usage: "operator reason recorded in the audit", Required: true},
	{Name: "accept-unproven-drain", Bool: true, Usage: "accept residual identity uncertainty for this guard only (requires --expected-revision)"},
	{Name: "expected-revision", Usage: "binding revision from workspace recovery-list for --accept-unproven-drain"},
	{Name: "allow-unknown", Usage: "audited justification for an authenticated cancel when receipt lookup is unavailable"},
	{Name: "legacy-host-attestation", Usage: "audited statement that this machine and PID namespace ran a binding recorded without dispatcher identity"},
	{Name: "json", Usage: "emit the settlement receipt as a single JSON object", Bool: true},
}
