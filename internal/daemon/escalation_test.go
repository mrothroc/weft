package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// TestGenericEscalation_RegisterAndHandle registers a custom escalation handler
// for a non-SDLC entity type ("deployment") and verifies it triggers correctly
// when an escalation is raised for that entity type.
func TestGenericEscalation_RegisterAndHandle(t *testing.T) {
	router := NewEscalationRouter()

	var handled EscalationRequest
	handler := EscalationHandlerFunc(func(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
		handled = req
		return &EscalationResult{
			Handled:  true,
			Message:  "deployment paused for approval",
			Metadata: map[string]string{"approver": "ops-team"},
		}, nil
	})

	router.Register("deployment", handler)

	req := EscalationRequest{
		EntityType: "deployment",
		EntityID:   "deploy-abc-123",
		Reason:     "requires_approval",
		Question:   "Deploy to production?",
		Options:    []string{"approve", "reject", "defer"},
		Source:     "ci-pipeline",
		Metadata:   map[string]string{"environment": "prod", "version": "v2.1.0"},
	}

	result, err := router.Handle(context.Background(), req)
	if err != nil {
		t.Fatalf("Handle returned error: %v", err)
	}

	// Verify the handler received the correct request.
	if handled.EntityType != "deployment" {
		t.Errorf("EntityType = %q, want %q", handled.EntityType, "deployment")
	}
	if handled.EntityID != "deploy-abc-123" {
		t.Errorf("EntityID = %q, want %q", handled.EntityID, "deploy-abc-123")
	}
	if handled.Reason != "requires_approval" {
		t.Errorf("Reason = %q, want %q", handled.Reason, "requires_approval")
	}
	if handled.Question != "Deploy to production?" {
		t.Errorf("Question = %q, want %q", handled.Question, "Deploy to production?")
	}
	if len(handled.Options) != 3 || handled.Options[0] != "approve" {
		t.Errorf("Options = %v, want [approve reject defer]", handled.Options)
	}
	if handled.Source != "ci-pipeline" {
		t.Errorf("Source = %q, want %q", handled.Source, "ci-pipeline")
	}
	if handled.Metadata["environment"] != "prod" {
		t.Errorf("Metadata[environment] = %q, want %q", handled.Metadata["environment"], "prod")
	}

	// Verify the result.
	if !result.Handled {
		t.Error("expected Handled to be true")
	}
	if result.Message != "deployment paused for approval" {
		t.Errorf("Message = %q, want %q", result.Message, "deployment paused for approval")
	}
	if result.Metadata["approver"] != "ops-team" {
		t.Errorf("Metadata[approver] = %q, want %q", result.Metadata["approver"], "ops-team")
	}
}

// TestGenericEscalation_MultipleEntityTypes registers handlers for multiple
// non-SDLC entity types and verifies each routes correctly.
func TestGenericEscalation_MultipleEntityTypes(t *testing.T) {
	router := NewEscalationRouter()

	var infraCalled, alertCalled bool

	router.Register("infrastructure", EscalationHandlerFunc(func(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
		infraCalled = true
		return &EscalationResult{Handled: true, Message: "infra escalated"}, nil
	}))

	router.Register("alert", EscalationHandlerFunc(func(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
		alertCalled = true
		return &EscalationResult{Handled: true, Message: "alert escalated"}, nil
	}))

	// Handle infrastructure escalation.
	_, err := router.Handle(context.Background(), EscalationRequest{
		EntityType: "infrastructure",
		EntityID:   "vpc-001",
		Reason:     "capacity_exceeded",
	})
	if err != nil {
		t.Fatalf("Handle infrastructure: %v", err)
	}
	if !infraCalled {
		t.Error("infrastructure handler was not called")
	}
	if alertCalled {
		t.Error("alert handler should not have been called")
	}

	// Handle alert escalation.
	_, err = router.Handle(context.Background(), EscalationRequest{
		EntityType: "alert",
		EntityID:   "alert-500",
		Reason:     "sev1_unacknowledged",
	})
	if err != nil {
		t.Fatalf("Handle alert: %v", err)
	}
	if !alertCalled {
		t.Error("alert handler was not called")
	}
}

// TestGenericEscalation_UnregisteredEntityType verifies that handling an
// escalation for an unregistered entity type returns ErrNoHandler.
func TestGenericEscalation_UnregisteredEntityType(t *testing.T) {
	router := NewEscalationRouter()

	_, err := router.Handle(context.Background(), EscalationRequest{
		EntityType: "unknown_entity",
		EntityID:   "id-1",
		Reason:     "some_reason",
	})
	if err == nil {
		t.Fatal("expected error for unregistered entity type")
	}
	if !errors.Is(err, ErrNoHandler) {
		t.Errorf("error = %v, want ErrNoHandler", err)
	}
}

// TestGenericEscalation_HandlerError verifies that handler errors propagate
// through the router.
func TestGenericEscalation_HandlerError(t *testing.T) {
	router := NewEscalationRouter()

	handlerErr := errors.New("database connection lost")
	router.Register("service", EscalationHandlerFunc(func(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
		return nil, handlerErr
	}))

	_, err := router.Handle(context.Background(), EscalationRequest{
		EntityType: "service",
		EntityID:   "svc-api",
		Reason:     "health_check_failed",
	})
	if err == nil {
		t.Fatal("expected error from handler")
	}
	if !errors.Is(err, handlerErr) {
		t.Errorf("error = %v, want %v", err, handlerErr)
	}
}

// TestGenericEscalation_ContextCancellation verifies that a cancelled context
// is visible to the handler.
func TestGenericEscalation_ContextCancellation(t *testing.T) {
	router := NewEscalationRouter()

	router.Register("pipeline", EscalationHandlerFunc(func(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return &EscalationResult{Handled: true}, nil
	}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	_, err := router.Handle(ctx, EscalationRequest{
		EntityType: "pipeline",
		EntityID:   "pipe-1",
		Reason:     "stage_timeout",
	})
	if err == nil {
		t.Fatal("expected error from cancelled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want context.Canceled", err)
	}
}

// TestGenericEscalation_ConcurrentHandling verifies thread safety of the router.
func TestGenericEscalation_ConcurrentHandling(t *testing.T) {
	router := NewEscalationRouter()

	var mu sync.Mutex
	callCount := 0

	router.Register("metric", EscalationHandlerFunc(func(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
		mu.Lock()
		callCount++
		mu.Unlock()
		return &EscalationResult{Handled: true}, nil
	}))

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = router.Handle(context.Background(), EscalationRequest{
				EntityType: "metric",
				EntityID:   "metric-" + string(rune('0'+i%10)),
				Reason:     "threshold_breach",
			})
		}(i)
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if callCount != 100 {
		t.Errorf("callCount = %d, want 100", callCount)
	}
}

// TestGenericEscalation_ReplaceHandler verifies that re-registering a handler
// for the same entity type replaces the old one.
func TestGenericEscalation_ReplaceHandler(t *testing.T) {
	router := NewEscalationRouter()

	router.Register("workflow", EscalationHandlerFunc(func(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
		return &EscalationResult{Handled: true, Message: "v1"}, nil
	}))

	router.Register("workflow", EscalationHandlerFunc(func(ctx context.Context, req EscalationRequest) (*EscalationResult, error) {
		return &EscalationResult{Handled: true, Message: "v2"}, nil
	}))

	result, err := router.Handle(context.Background(), EscalationRequest{
		EntityType: "workflow",
		EntityID:   "wf-1",
		Reason:     "step_failed",
	})
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if result.Message != "v2" {
		t.Errorf("Message = %q, want %q (replacement handler)", result.Message, "v2")
	}
}

// TestGenericEscalation_EmptyEntityType verifies that an empty entity type
// returns ErrNoHandler rather than panicking.
func TestGenericEscalation_EmptyEntityType(t *testing.T) {
	router := NewEscalationRouter()

	_, err := router.Handle(context.Background(), EscalationRequest{
		EntityType: "",
		EntityID:   "id-1",
		Reason:     "reason",
	})
	if err == nil {
		t.Fatal("expected error for empty entity type")
	}
	if !errors.Is(err, ErrNoHandler) {
		t.Errorf("error = %v, want ErrNoHandler", err)
	}
}
