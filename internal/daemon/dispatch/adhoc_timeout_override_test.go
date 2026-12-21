//go:build unix

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

func durationPtr(d time.Duration) *time.Duration { return &d }

// legacyDispatchInput mirrors the pre-change DispatchInput shape. If a new
// field omits its zero value, marshaling the new type with a nil RunTimeout
// must be byte-identical, keeping the admission digest that scopes replay.
type legacyDispatchInput struct {
	dispatch.EnqueueInput
	Placement      string
	StageRange     *worker.WorkflowRange `json:",omitempty"`
	ImageSelection string                `json:",omitempty"`
}

// TestAdhocRunTimeoutFrozenSource pins the frozen admission's effective timeout
// and the source that actually won for the dispatch level.
func TestAdhocRunTimeoutFrozenSource(t *testing.T) {
	cases := []struct {
		name            string
		run             *time.Duration
		executorDefault *time.Duration
		wantEffective   time.Duration
		wantSource      string
	}{
		{"per-run-flag", durationPtr(5 * time.Minute), durationPtr(20 * time.Minute), 20 * time.Minute, "executor"},
		{"executor", nil, durationPtr(20 * time.Minute), 20 * time.Minute, "executor"},
		{"daemon-default", nil, nil, dispatch.DefaultExecutionTimeout, "daemon_default"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, _, _, _, deps := adhocFixture(t, false)
			cfg := dispatch.ConfigSnapshot{}
			if tc.executorDefault != nil {
				cfg.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {ExecutionTimeout: tc.executorDefault}}
			}
			input := adhocInput()
			input.AdmissionKey = "timeout-" + tc.name
			input.RunTimeout = tc.run
			prepared, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, cfg)
			if err != nil {
				t.Fatal(err)
			}
			prepared.FinalizeSession(t.Context())

			db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var frozen []byte
			if err := db.QueryRow("SELECT frozen_request FROM dispatch_admissions WHERE operation_key=?", input.AdmissionKey).Scan(&frozen); err != nil {
				t.Fatal(err)
			}
			var got struct {
				DispatchEffectiveTimeout time.Duration
				DispatchTimeoutSource    string
				Input                    struct{ RunTimeout *time.Duration }
			}
			if err := json.Unmarshal(frozen, &got); err != nil {
				t.Fatal(err)
			}
			if got.DispatchEffectiveTimeout != tc.wantEffective {
				t.Errorf("dispatch effective timeout = %s, want %s", got.DispatchEffectiveTimeout, tc.wantEffective)
			}
			if got.DispatchTimeoutSource != tc.wantSource {
				t.Errorf("dispatch timeout source = %q, want %q", got.DispatchTimeoutSource, tc.wantSource)
			}
			if tc.run == nil && got.Input.RunTimeout != nil || tc.run != nil && (got.Input.RunTimeout == nil || *got.Input.RunTimeout != *tc.run) {
				t.Errorf("frozen Input.RunTimeout = %v, want %v", got.Input.RunTimeout, tc.run)
			}
		})
	}
}

// TestAdhocRunTimeoutLeaseContract proves the budget is independent of the lease attempt cap.
func TestAdhocRunTimeoutLeaseContract(t *testing.T) {
	_, _, _, adhoc, deps := adhocFixture(t, false)
	runTimeout := 5 * time.Minute
	var captured time.Duration
	adhoc.WrapRunOnce = func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
		return func(ctx context.Context, in worker.RunInput) (worker.RunObservation, error) {
			captured = in.RunTimeout
			if in.Lease.Contract.RunExecutionTimeout != nil {
				t.Error("run budget replaced attempt timeout")
			}
			return next(ctx, in)
		}
	}
	input := adhocInput()
	input.AdmissionKey = "timeout-lease"
	input.RunTimeout = &runTimeout
	if _, err := dispatch.NewService(deps).Dispatch(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	if captured != runTimeout {
		t.Fatalf("RunInput.RunTimeout = %v, want %s", captured, runTimeout)
	}
}

// TestAdhocDispatchInputLegacyBytesUnchanged proves the new field is omitempty
// and a request without a per-run timeout marshals exactly as the pre-change
// shape, so the admission digest that scopes replay is unchanged.
func TestAdhocDispatchInputLegacyBytesUnchanged(t *testing.T) {
	newBytes, err := json.Marshal(dispatch.DispatchInput{EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture work", Executor: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	oldBytes, err := json.Marshal(legacyDispatchInput{EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture work", Executor: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(newBytes, oldBytes) {
		t.Fatalf("legacy input bytes drifted:\n got  %s\n want %s", newBytes, oldBytes)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(newBytes, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["RunTimeout"]; present {
		t.Fatalf("nil RunTimeout must be omitted: %s", newBytes)
	}
}

// TestAdhocTimeoutFrozenReplayCompatibility rewrites a recorded admission's
// frozen bytes to the pre-change shape (no new fields) and re-issues the same
// key without --timeout. The digest must still match, so the existing admission
// replays exactly as before and its evidence is not rewritten.
func TestAdhocTimeoutFrozenReplayCompatibility(t *testing.T) {
	root, _, _, _, deps := adhocFixture(t, false)
	input := adhocInput()
	input.AdmissionKey = "timeout-compat"
	service := dispatch.NewService(deps)
	cfg, err := service.SnapshotConfig()
	if err != nil {
		t.Fatal(err)
	}
	first, err := service.PrepareDispatch(t.Context(), input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	first.FinalizeSession(t.Context())

	db, err := sql.Open("sqlite", filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var frozen []byte
	if err := db.QueryRow("SELECT frozen_request FROM dispatch_admissions WHERE operation_key=?", input.AdmissionKey).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(frozen, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "DispatchEffectiveTimeout")
	delete(fields, "DispatchTimeoutSource")
	oldBytes, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE dispatch_admissions SET frozen_request=? WHERE operation_key=?", oldBytes, input.AdmissionKey); err != nil {
		t.Fatal(err)
	}

	replayed, err := dispatch.NewService(deps).PrepareDispatch(t.Context(), input, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replayed.FinalizeSession(t.Context())
	if _, submitErr := replayed.Submit(t.Context()); !errors.Is(submitErr, dispatch.ErrDispatchReplay) {
		t.Fatalf("re-issue without --timeout = %v, want ErrDispatchReplay", submitErr)
	}
	var after []byte
	if err := db.QueryRow("SELECT frozen_request FROM dispatch_admissions WHERE operation_key=?", input.AdmissionKey).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, oldBytes) {
		t.Fatalf("replay rewrote frozen evidence:\n got  %s\n want %s", after, oldBytes)
	}
}
