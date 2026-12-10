package mcp_test

import "context"

// Positive provider doubles explicitly implement the required contract.
func (q *cancellingEnqueuer) ValidateRunContract(context.Context) error    { return nil }
func (q *countingEnqueuer) ValidateRunContract(context.Context) error      { return nil }
func (q *dispatchEffectJournal) ValidateRunContract(context.Context) error { return nil }
func (q *enqueueTestEnqueuer) ValidateRunContract(context.Context) error   { return nil }
func (q *enqueueTestLocalQueue) ValidateRunContract(context.Context) error { return nil }
func (q *mockEnqueuer) ValidateRunContract(context.Context) error          { return nil }
func (q *recordingEnqueuer) ValidateRunContract(context.Context) error     { return nil }

func (q *cancellingEnqueuer) ValidateLifecycleContract(context.Context) error    { return nil }
func (q *countingEnqueuer) ValidateLifecycleContract(context.Context) error      { return nil }
func (q *dispatchEffectJournal) ValidateLifecycleContract(context.Context) error { return nil }
func (q *enqueueTestEnqueuer) ValidateLifecycleContract(context.Context) error   { return nil }
func (q *enqueueTestLocalQueue) ValidateLifecycleContract(context.Context) error { return nil }
func (q *mockEnqueuer) ValidateLifecycleContract(context.Context) error          { return nil }
func (q *recordingEnqueuer) ValidateLifecycleContract(context.Context) error     { return nil }
