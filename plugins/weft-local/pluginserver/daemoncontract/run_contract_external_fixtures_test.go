package daemoncontract_test

import "context"

// Positive provider doubles explicitly implement the required contract.
func (q *lateEntryQueue) ValidateRunContract(context.Context) error       { return nil }
func (q *lateEntryQueue) ValidateLifecycleContract(context.Context) error { return nil }
