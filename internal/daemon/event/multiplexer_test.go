package event

import (
	"sort"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
)

func TestEventMultiplexer_SingleSource(t *testing.T) {
	mux := NewMultiplexer(10)
	defer mux.Close()

	ch := make(chan executor.Event, 5)
	mux.Add("task-1", ch)

	ch <- executor.ProgressEvent{TaskID: "task-1", Percentage: 50, Message: "halfway"}
	ch <- executor.CompleteEvent{TaskID: "task-1"}
	close(ch)

	out := mux.Output()

	evt1 := <-out
	prog, ok := evt1.(executor.ProgressEvent)
	if !ok {
		t.Fatalf("expected ProgressEvent, got %T", evt1)
	}
	if prog.TaskID != "task-1" || prog.Percentage != 50 {
		t.Errorf("unexpected progress: %+v", prog)
	}

	evt2 := <-out
	comp, ok := evt2.(executor.CompleteEvent)
	if !ok {
		t.Fatalf("expected CompleteEvent, got %T", evt2)
	}
	if comp.TaskID != "task-1" {
		t.Errorf("unexpected task_id: %s", comp.TaskID)
	}
}

func TestEventMultiplexer_MultipleSources(t *testing.T) {
	mux := NewMultiplexer(20)

	ch1 := make(chan executor.Event, 5)
	ch2 := make(chan executor.Event, 5)
	ch3 := make(chan executor.Event, 5)

	mux.Add("task-1", ch1)
	mux.Add("task-2", ch2)
	mux.Add("task-3", ch3)

	if mux.ActiveCount() != 3 {
		t.Fatalf("expected 3 active sources, got %d", mux.ActiveCount())
	}

	ch1 <- executor.ProgressEvent{TaskID: "task-1", Percentage: 25}
	ch2 <- executor.ProgressEvent{TaskID: "task-2", Percentage: 50}
	ch3 <- executor.ProgressEvent{TaskID: "task-3", Percentage: 75}

	close(ch1)
	close(ch2)
	close(ch3)

	// Collect all events
	var events []executor.Event
	timeout := time.After(2 * time.Second)
	for i := 0; i < 3; i++ {
		select {
		case evt := <-mux.Output():
			events = append(events, evt)
		case <-timeout:
			t.Fatalf("timed out waiting for events, got %d of 3", len(events))
		}
	}

	// Verify all task IDs present (order not guaranteed)
	taskIDs := make(map[string]bool)
	for _, evt := range events {
		prog := evt.(executor.ProgressEvent)
		taskIDs[prog.TaskID] = true
	}
	for _, id := range []string{"task-1", "task-2", "task-3"} {
		if !taskIDs[id] {
			t.Errorf("missing event for %s", id)
		}
	}

	mux.Close()
}

func TestEventMultiplexer_DynamicAdd(t *testing.T) {
	mux := NewMultiplexer(10)
	defer mux.Close()

	// Start with one source
	ch1 := make(chan executor.Event, 5)
	mux.Add("task-1", ch1)

	ch1 <- executor.ProgressEvent{TaskID: "task-1", Percentage: 10}

	evt := <-mux.Output()
	if evt.(executor.ProgressEvent).TaskID != "task-1" {
		t.Fatal("expected task-1 event")
	}

	// Dynamically add a second source
	ch2 := make(chan executor.Event, 5)
	mux.Add("task-2", ch2)

	if mux.ActiveCount() != 2 {
		t.Fatalf("expected 2 active sources, got %d", mux.ActiveCount())
	}

	ch2 <- executor.ProgressEvent{TaskID: "task-2", Percentage: 20}

	evt = <-mux.Output()
	if evt.(executor.ProgressEvent).TaskID != "task-2" {
		t.Fatal("expected task-2 event")
	}

	close(ch1)
	close(ch2)
}

func TestEventMultiplexer_ChannelClosure(t *testing.T) {
	mux := NewMultiplexer(10)
	defer mux.Close()

	ch1 := make(chan executor.Event, 5)
	ch2 := make(chan executor.Event, 5)
	mux.Add("task-1", ch1)
	mux.Add("task-2", ch2)

	// Close ch1 — ch2 should still work
	close(ch1)

	// Give the goroutine time to notice closure
	time.Sleep(50 * time.Millisecond)

	// ch2 still works
	ch2 <- executor.ProgressEvent{TaskID: "task-2", Percentage: 100}
	evt := <-mux.Output()
	if evt.(executor.ProgressEvent).TaskID != "task-2" {
		t.Fatal("expected task-2 event after ch1 closure")
	}

	// Active count should have decremented
	if count := mux.ActiveCount(); count != 1 {
		t.Errorf("expected 1 active source after ch1 closure, got %d", count)
	}

	close(ch2)
}

func TestEventMultiplexer_ConcurrentEvents(t *testing.T) {
	mux := NewMultiplexer(100)
	defer mux.Close()

	const numSources = 10
	const eventsPerSource = 20

	var wg sync.WaitGroup
	for i := 0; i < numSources; i++ {
		ch := make(chan executor.Event, eventsPerSource)
		taskID := taskIDFromIndex(i)
		mux.Add(taskID, ch)

		wg.Add(1)
		go func(ch chan executor.Event, taskID string) {
			defer wg.Done()
			for j := 0; j < eventsPerSource; j++ {
				ch <- executor.ProgressEvent{
					TaskID:     taskID,
					Percentage: (j + 1) * (100 / eventsPerSource),
					Message:    "progress",
				}
			}
			close(ch)
		}(ch, taskID)
	}

	// Collect all events
	collected := make(map[string]int)
	var mu sync.Mutex
	totalExpected := numSources * eventsPerSource

	done := make(chan struct{})
	go func() {
		for evt := range mux.Output() {
			prog := evt.(executor.ProgressEvent)
			mu.Lock()
			collected[prog.TaskID]++
			mu.Unlock()
		}
		close(done)
	}()

	wg.Wait()

	// Wait for all events to be consumed, then close
	deadline := time.After(5 * time.Second)
	for {
		mu.Lock()
		total := 0
		for _, c := range collected {
			total += c
		}
		mu.Unlock()
		if total >= totalExpected {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("timed out: got %d of %d events", total, totalExpected)
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}

	// Verify counts per source
	mu.Lock()
	defer mu.Unlock()
	for i := 0; i < numSources; i++ {
		taskID := taskIDFromIndex(i)
		if collected[taskID] != eventsPerSource {
			t.Errorf("task %s: got %d events, want %d", taskID, collected[taskID], eventsPerSource)
		}
	}
}

func TestEventMultiplexer_ActiveCount(t *testing.T) {
	mux := NewMultiplexer(10)
	defer mux.Close()

	if mux.ActiveCount() != 0 {
		t.Fatalf("expected 0 active, got %d", mux.ActiveCount())
	}

	ch1 := make(chan executor.Event)
	ch2 := make(chan executor.Event)
	mux.Add("t1", ch1)
	mux.Add("t2", ch2)

	if mux.ActiveCount() != 2 {
		t.Fatalf("expected 2 active, got %d", mux.ActiveCount())
	}

	close(ch1)
	close(ch2)

	// Wait for goroutines to notice
	deadline := time.After(2 * time.Second)
	for mux.ActiveCount() != 0 {
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for active count to reach 0, got %d", mux.ActiveCount())
		default:
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestEventMultiplexer_CloseOutputChannel(t *testing.T) {
	mux := NewMultiplexer(10)

	ch := make(chan executor.Event, 1)
	mux.Add("task-1", ch)
	ch <- executor.ProgressEvent{TaskID: "task-1", Percentage: 100}
	close(ch)

	// Drain the event
	<-mux.Output()

	// Close the multiplexer
	mux.Close()

	// Output channel should be closed
	_, ok := <-mux.Output()
	if ok {
		t.Fatal("expected output channel to be closed after Close()")
	}
}

func TestEventMultiplexer_EventRouting(t *testing.T) {
	// Verify events from different task IDs arrive correctly on the output channel
	mux := NewMultiplexer(10)
	defer mux.Close()

	ch1 := make(chan executor.Event, 2)
	ch2 := make(chan executor.Event, 2)
	mux.Add("task-a", ch1)
	mux.Add("task-b", ch2)

	// Send different event types
	ch1 <- executor.ProgressEvent{TaskID: "task-a", Percentage: 50}
	ch2 <- executor.FailedEvent{TaskID: "task-b", Reason: "error"}

	close(ch1)
	close(ch2)

	var events []executor.Event
	timeout := time.After(2 * time.Second)
	for i := 0; i < 2; i++ {
		select {
		case evt := <-mux.Output():
			events = append(events, evt)
		case <-timeout:
			t.Fatalf("timed out collecting events")
		}
	}

	// Sort by type for deterministic checks
	sort.Slice(events, func(i, j int) bool {
		return events[i].Type() < events[j].Type()
	})

	// "failed" < "progress" alphabetically
	if _, ok := events[0].(executor.FailedEvent); !ok {
		t.Errorf("expected FailedEvent first, got %T", events[0])
	}
	if _, ok := events[1].(executor.ProgressEvent); !ok {
		t.Errorf("expected ProgressEvent second, got %T", events[1])
	}
}

func taskIDFromIndex(i int) string {
	return "task-" + string(rune('a'+i))
}
