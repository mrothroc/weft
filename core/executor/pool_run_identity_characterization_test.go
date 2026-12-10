package executor

import (
	"context"
	"encoding/json"
	"testing"
)

func TestPoolRunIdentityCharacterization_GrantAndCorrelationStayDistinct(t *testing.T) {
	lease := TaskLease{
		TaskID: "subject", ExecutionID: "invocation", LeaseToken: "private-grant",
		LeaseGeneration: "opaque-generation", TaskToken: "private-credential",
	}
	raw, err := json.Marshal(lease)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"task_id": "subject", "execution_id": "invocation",
		"lease_token": "private-grant", "lease_generation": "opaque-generation",
	} {
		var got string
		if err := json.Unmarshal(fields[key], &got); err != nil || got != want {
			t.Fatalf("%s = %q, error %v; want %q", key, got, err, want)
		}
	}
	if _, present := fields["task_token"]; present {
		t.Fatal("task credential became serializable")
	}
}

func TestPoolRunIdentityCharacterization_DetachedContextPreservesBinding(t *testing.T) {
	want := LeaseBinding{
		TaskID: "subject", ExecutionID: "invocation",
		Lease: LeaseRef{Token: "private-grant", Generation: "opaque-generation"},
	}
	ctx, cancel := context.WithCancel(WithLeaseBinding(t.Context(), want))
	cancel()
	detached := context.WithoutCancel(ctx)
	got, ok := LeaseBindingFromContext(detached)
	if !ok || !got.Equal(want) || detached.Err() != nil {
		t.Fatalf("detached binding=%+v present=%v error=%v, want original binding", got, ok, detached.Err())
	}
}
