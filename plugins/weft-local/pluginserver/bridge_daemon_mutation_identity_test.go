package pluginserver

import (
	"context"
	"encoding/json"
	"runtime"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

func TestExecutionMutationEquivalentBindingsShareGate(t *testing.T) {
	t.Parallel()
	lease := executor.LeaseRef{Token: "private-grant", Generation: "1"}
	binding := executor.LeaseBinding{ExecutionID: "execution", TaskID: "subject", Lease: lease, Run: executor.RunBinding{RunID: "run", Attempt: 1, DispatchedAt: time.Now(), Placement: "pool", Lease: lease}}
	data, err := json.Marshal(binding)
	if err != nil {
		t.Fatal(err)
	}
	var roundtrip executor.LeaseBinding
	if err := json.Unmarshal(data, &roundtrip); err != nil {
		t.Fatal(err)
	}
	if !binding.Equal(roundtrip) {
		t.Fatal("fixture bindings must represent the same identity")
	}
	audit := newExecutionMutationAudit()
	t.Cleanup(func() { audit.check(t) })
	backend := audit.track(t, &daemonWorkerBackend{})
	release, err := acquireExecutionMutation(t.Context(), backend, binding)
	if err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	releaseFirst := func() { once.Do(release) }
	defer releaseFirst()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	type acquisition struct {
		release func()
		err     error
	}
	acquired := make(chan acquisition, 1)
	go func() {
		release, err := acquireExecutionMutation(ctx, backend, roundtrip)
		acquired <- acquisition{release, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case result := <-acquired:
			if result.release != nil {
				result.release()
			}
			t.Fatalf("equivalent binding acquired a separate gate before first release: %v", result.err)
		default:
		}
		executionMutations.Lock()
		waiting := false
		for key, gate := range executionMutations.entries {
			if key.backend == backend && gate.refs == 2 {
				waiting = true
			}
		}
		executionMutations.Unlock()
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second mutation did not reach the shared gate")
		}
		runtime.Gosched()
	}
	select {
	case result := <-acquired:
		if result.release != nil {
			result.release()
		}
		t.Fatalf("waiting mutation passed the held gate: %v", result.err)
	default:
	}
	releaseFirst()
	select {
	case result := <-acquired:
		if result.err != nil {
			t.Fatal(result.err)
		}
		result.release()
	case <-time.After(5 * time.Second):
		t.Fatal("second mutation remained blocked after first released")
	}
}
