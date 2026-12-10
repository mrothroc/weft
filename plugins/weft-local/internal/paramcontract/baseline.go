package paramcontract

// Suppression is an exact schema-generation omission, never a guard exemption.
type Suppression struct{ Tool, Action, Parameter, TaskID string }

// Baseline inventories deferred wiring defects. Every entry names the filed task
// that RETIRES it, which is what makes this an inventory rather than an amnesty;
// TestParameterContractArtifacts rejects a non-numeric or placeholder id, so that
// rule is enforced rather than remembered. Full definitions retain every property,
// so deleting an entry restores it to the advertised schema on the next
// generation - and back into the guard's universe.
//
// Re-point an entry at a new task id only when the defect itself moved. If the
// handler now consumes the parameter, the entry is STALE and the same test says
// so by name: delete it.
var Baseline = []Suppression{}
