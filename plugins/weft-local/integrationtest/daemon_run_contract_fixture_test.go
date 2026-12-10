package integrationtest

import "context"

// Positive enqueue doubles explicitly implement the negotiated provider contract.
// Production providers validate and persist the actual admission through their own adapters.
func (*mockEnqueuer) ValidateRunContract(context.Context) error          { return nil }
func (*enqueueTestEnqueuer) ValidateRunContract(context.Context) error   { return nil }
func (*enqueueTestLocalQueue) ValidateRunContract(context.Context) error { return nil }
