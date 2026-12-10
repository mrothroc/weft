package dispatch_test

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestRedispatchAcceptedResolutionFailureReturned(t *testing.T) {
	deps, probe := newRedispatchFixture(t)
	cause := errors.New("resolution unavailable")
	probe.resolveErr = cause
	p := prepareRedispatch(t, deps, "")
	probe.effects = nil
	out, err := p.Submit(t.Context())
	p.FinalizeSession(t.Context())
	if !errors.Is(err, cause) || out.Status != "occurrence_needs_operator_recovery" || out.RunID == "" {
		t.Fatalf("accepted resolution failure hidden: %+v error=%v", out, err)
	}
	raw, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["submission_outcome"] != "accepted" || fields["resolution_error"] == "" || fields["resolution_error"] == nil {
		t.Fatalf("accepted identity/cause missing: %s", raw)
	}
	if len(probe.ends) != 0 {
		t.Fatalf("accepted session abandoned: %v", probe.ends)
	}
	// Host-owned post-acceptance resolution: a failed resolution cannot subscribe before commit.
	if len(probe.effects) < 2 || probe.effects[len(probe.effects)-1] != "resolve" {
		t.Fatalf("accepted work unsubscribed: %v", probe.effects)
	}
	probe.resolveErr = nil
	replay := prepareRedispatch(t, deps, "")
	accepted, err := replay.Submit(t.Context())
	replay.FinalizeSession(t.Context())
	// Host-owned post-acceptance resolution: committed retry subscribes without another enqueue or abandonment.
	if err != nil || accepted.RunID != out.RunID || len(probe.requests) != 1 || len(probe.ends) != 0 || probe.effects[len(probe.effects)-1] != "subscribe" {
		t.Fatalf("accepted settlement retry=%+v err=%v effects=%v", accepted, err, probe.effects)
	}
}
