package environmentreport

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/poolcoordproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/redaction"
)

func TestEnvironmentProblemReadAuthority(t *testing.T) {
	for _, key := range redaction.EnvKeys() {
		t.Setenv(key, "")
	}
	calls := 0
	stale := errors.New("owner changed")
	changed := false
	validate := func(string) error {
		if changed {
			return stale
		}
		return nil
	}
	invoke := func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		calls++
		if method != "environment_problems" {
			t.Fatalf("unexpected call %q", method)
		}
		p, err := daemonproto.DecodeEnvironmentProblemsParams(raw)
		if err != nil || p.Root != "/root" || p.ProviderNamespace != "n" || p.ProjectID != "project" {
			t.Fatalf("invalid request %+v %v", p, err)
		}
		if p.Mode == "inspect" && p.RunID != "run" {
			t.Fatal("wrong run")
		}
		return json.Marshal(daemonproto.EnvironmentProblemsResult{EnvironmentProblemsParams: p, Items: []daemonproto.EnvironmentProblemRow{{RunID: "run", Source: "worker", TaskID: "task", ProjectID: "project", ExecutionID: "e", Generation: "1", Attempt: 1, Kind: "credential", Detail: "registry unavailable", Pending: true, OccurredAt: "2026-12-01T00:00:00.000000000Z"}}})
	}
	binding := plugin.ComponentBinding{Component: "daemon", Owner: "local"}
	reader := NewReader(binding, "/root", "n", validate, invoke)
	if _, err := reader.Pending(t.Context(), "project", 1, ""); !errors.Is(err, ErrUnsupported) || calls != 0 {
		t.Fatal("probed old daemon")
	}
	binding.Capabilities = []plugin.CapabilityDecl{{Name: daemonproto.CapabilityEnvironmentProblems}}
	reader = NewReader(binding, "/root", "n", validate, invoke)
	if _, err := reader.Pending(t.Context(), "project", -1, ""); err == nil || calls != 0 {
		t.Fatal("invalid request reached provider")
	}
	page, err := reader.Pending(t.Context(), "project", 1, "")
	if err != nil || len(page.Items) != 1 || page.Items[0].Kind != "credential" || page.Items[0].Detail != "registry unavailable" || calls != 1 {
		t.Fatalf("pending: %+v %v", page, err)
	}
	if row, err := reader.Inspect(t.Context(), Inspection{ProjectID: "project", RunID: "run"}); err != nil || row == nil || *row != page.Items[0] || calls != 2 {
		t.Fatalf("inspect: %+v %v", row, err)
	}
	reader = NewReader(binding, "/root", "n", validate, func(ctx context.Context, m string, p json.RawMessage) (json.RawMessage, error) {
		changed = true
		return invoke(ctx, m, p)
	})
	if row, err := reader.Inspect(t.Context(), Inspection{ProjectID: "project", RunID: "run"}); !errors.Is(err, stale) || row != nil || calls != 3 {
		t.Fatal("returned a reply after owner change")
	}
	if _, err := reader.Pending(t.Context(), "project", 1, ""); !errors.Is(err, stale) || calls != 3 {
		t.Fatal("called stale owner")
	}
}

func TestEnvironmentProblemReadRedaction(t *testing.T) {
	const secret = "synthetic-secret-canary"
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	if text := safeDetail("credential", "denied "+secret, redaction.New(secret), nil); strings.Contains(text, secret) || !strings.Contains(text, redaction.Marker) {
		t.Error("literal survived")
	}
	if text := safeDetail("other", "ordinary detail", nil, nil); text != "ordinary detail" {
		t.Error("empty inventory lost safe detail")
	}
	if buf.Len() != 0 {
		t.Error("unnecessary detail replacement")
	}
	for _, tt := range []struct {
		text string
		err  error
	}{{secret, errors.New(secret)}, {strings.Repeat("x", 1025), nil}} {
		buf.Reset()
		if text := safeDetail("credential", tt.text, nil, tt.err); text != redaction.DiagnosticUnavailable {
			t.Error("unsafe fallback")
		}
		var fields map[string]any
		if json.Unmarshal(buf.Bytes(), &fields) != nil || fields["level"] != "DEBUG" || fields["kind"] != "credential" || strings.Contains(buf.String(), tt.text) {
			t.Error("expected one safe structured debug event")
		}
	}
}

func TestEnvironmentProblemOldPeer(t *testing.T) {
	// Frozen failure arms of the old readers. An added member must be
	// detectable even if the current provider decoder also learns it.
	const reason = "ENVIRONMENT_PROBLEM/v1 tool_failure no output"
	p := executor.EnvironmentProblem{Kind: "tool_failure", Detail: "no output"}
	if p.FailureReason() != reason {
		t.Fatal("unexpected failure reason")
	}
	var worker struct {
		LeaseToken   string                    `json:"lease_token"`
		Reason       string                    `json:"reason"`
		ProcessDrain *daemonproto.ProcessDrain `json:"process_drain"`
	}
	var adhoc struct {
		Message string `json:"message"`
	}
	var pool struct {
		Lock   poolcoordproto.ReceiptRef `json:"lock"`
		Reason string                    `json:"reason"`
		Drain  executor.DrainEvidence    `json:"drain"`
	}
	evidence := []execproc.ProcessEvidence{{Nonce: "launch", NotStarted: true, DrainKnown: true, Owned: []execproc.ProcessIdentity{}}}
	drain := daemonproto.ProcessDrain{State: "proven_drained", Evidence: evidence}
	for _, tt := range []struct {
		current, old any
		value        *string
	}{
		{daemonproto.WorkerFailParams{LeaseToken: "token", Reason: p.FailureReason(), ProcessDrain: &drain}, &worker, &worker.Reason},
		{daemonproto.TaskAdhocCommand{Message: p.FailureReason()}, &adhoc, &adhoc.Message},
		{poolcoordproto.FailCommand{Reason: p.FailureReason(), Drain: executor.DrainEvidence{State: drain.State, Evidence: evidence}}, &pool, &pool.Reason},
	} {
		raw, err := json.Marshal(tt.current)
		if err != nil {
			t.Fatal(err)
		}
		if err := jsonstrict.Decode(raw, tt.old); err != nil || *tt.value != reason {
			t.Fatalf("old reader rejected ordinary failure: %v", err)
		}
		mutated := append(raw[:len(raw)-1], []byte(`,"environment_problem":{}}`)...)
		if jsonstrict.Decode(mutated, tt.old) == nil {
			t.Fatal("old reader accepted extra member")
		}
	}
	if worker.ProcessDrain == nil || len(worker.ProcessDrain.Evidence) != 1 || len(pool.Drain.Evidence) != 1 {
		t.Fatal("lost drain evidence")
	}
	if _, ok := executor.EnvironmentProblemFromReason("ordinary failure"); ok {
		t.Fatal("promoted legacy prose")
	}
}

func TestEnvironmentProblemReadFailure(t *testing.T) {
	binding := plugin.ComponentBinding{Component: "daemon", Owner: "owner", Capabilities: []plugin.CapabilityDecl{{Name: daemonproto.CapabilityEnvironmentProblems}}}
	failure := errors.New("provider unavailable")
	calls := 0
	read := NewReader(binding, "/root", "n", func(string) error { return nil }, func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		calls++
		return nil, failure
	})
	if row, err := read.Inspect(t.Context(), Inspection{ProjectID: "project", RunID: "run"}); row != nil || !errors.Is(err, failure) || calls != 1 {
		t.Fatal("provider failure hidden or retried")
	}
}
