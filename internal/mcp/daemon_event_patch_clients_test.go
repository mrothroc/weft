package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/internal/taskevents"
)

func mustMarshal(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return raw
}

func TestProtocolPatchDownloader_Download(t *testing.T) {
	patch := []byte("diff --git a/x b/x\n+change\n")
	f := &fakeInvoke{result: mustMarshal(t, patchDownloadResult{
		Available:    true,
		PatchContent: patch,
		StatSummary:  " x | 1 +\n",
		PatchURI:     "gs://bucket/obj.patch",
		ObjectPath:   "obj.patch",
	})}
	d := NewProtocolPatchDownloader(f.invoke)

	res, err := d.Download(context.Background(), "t1")
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if f.gotMethod != daemonMethodPatchDownload {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodPatchDownload)
	}
	if p := decodeParams(t, f.gotParams); p["task_id"] != "t1" {
		t.Fatalf("task_id = %v", p["task_id"])
	}
	if res == nil {
		t.Fatal("result is nil")
	}
	if string(res.PatchContent) != string(patch) {
		t.Fatalf("patch content = %q", res.PatchContent)
	}
	if res.StatSummary != " x | 1 +\n" {
		t.Fatalf("stat summary = %q", res.StatSummary)
	}
	if res.PatchURI != "gs://bucket/obj.patch" || res.ObjectPath != "obj.patch" {
		t.Fatalf("uri/object = %q/%q", res.PatchURI, res.ObjectPath)
	}
}

func TestProtocolPatchDownloader_NotAvailable(t *testing.T) {
	f := &fakeInvoke{result: mustMarshal(t, patchDownloadResult{Available: false})}
	d := NewProtocolPatchDownloader(f.invoke)

	res, err := d.Download(context.Background(), "t1")
	if err != nil {
		t.Fatalf("Download: %v", err)
	}
	if res != nil {
		t.Fatalf("expected nil result for unavailable patch, got %+v", res)
	}
}

func TestProtocolPatchDownloader_PropagatesError(t *testing.T) {
	f := &fakeInvoke{err: errors.New("METHOD_NOT_SUPPORTED: patch_download")}
	d := NewProtocolPatchDownloader(f.invoke)

	if _, err := d.Download(context.Background(), "t1"); err == nil {
		t.Fatal("expected error to propagate")
	}
}

func TestProtocolEventSubscriber_PollDeliversTerminalEvent(t *testing.T) {
	f := &fakeInvoke{result: mustMarshal(t, eventPollResult{
		Events: []taskevents.Event{{TaskID: "t1", Type: taskevents.TaskEventCompleted}},
		Cursor: "c1",
	})}
	s := NewProtocolEventSubscriber(f.invoke)
	t.Cleanup(func() { _ = s.Close() })

	s.Subscribe("t1")

	select {
	case evt := <-s.Events():
		if evt.TaskID != "t1" {
			t.Fatalf("event task_id = %q", evt.TaskID)
		}
		if evt.Type != taskevents.TaskEventCompleted {
			t.Fatalf("event type = %q", evt.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
	}

	if f.gotMethod != daemonMethodEventPoll {
		t.Fatalf("method = %q, want %q", f.gotMethod, daemonMethodEventPoll)
	}
	p := decodeParams(t, f.gotParams)
	ids, ok := p["task_ids"].([]any)
	if !ok || len(ids) != 1 || ids[0] != "t1" {
		t.Fatalf("task_ids = %v", p["task_ids"])
	}
}

func TestProtocolEventSubscriber_NilInvokeSafe(t *testing.T) {
	s := NewProtocolEventSubscriber(nil)
	t.Cleanup(func() { _ = s.Close() })
	// Subscribe must not panic; the poll loop tolerates the nil-invoke error.
	s.Subscribe("t1")
	select {
	case <-s.Events():
		t.Fatal("did not expect an event from a nil invoker")
	case <-time.After(100 * time.Millisecond):
	}
}
