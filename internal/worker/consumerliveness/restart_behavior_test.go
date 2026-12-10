package consumerliveness_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type restartBehaviorError struct{ required bool }

func (*restartBehaviorError) Error() string                 { return "provider restart decision" }
func (e *restartBehaviorError) DaemonRestartRequired() bool { return e.required }

type restartLivenessClient struct {
	err   error
	calls int
}

func (*restartLivenessClient) ProviderName() string { return "restart-provider" }
func (c *restartLivenessClient) LastConsumerPulse(context.Context, string) (daemonproto.WorkerLivenessResult, error) {
	c.calls++
	return daemonproto.WorkerLivenessResult{}, c.err
}

func TestEvaluateConsumerLivenessRestartBehavior(t *testing.T) {
	latch := &restartBehaviorError{required: true}
	for _, tc := range []struct {
		name    string
		err     error
		restart bool
		state   string
	}{
		{name: "unwrapped", err: latch, restart: true},
		{name: "wrapped", err: fmt.Errorf("routed: %w", latch), restart: true},
		{name: "joined", err: errors.Join(errors.New("other failure"), latch), restart: true},
		{name: "false-behavior", err: &restartBehaviorError{}, state: consumerliveness.StateUnavailable},
		{name: "ordinary-error", err: errors.New("temporary failure"), state: consumerliveness.StateUnavailable},
		{name: "nil-error", state: consumerliveness.StateAbsent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &restartLivenessClient{err: tc.err}
			evaluation, err := consumerliveness.Evaluate(context.Background(), t.TempDir(), client, consumerliveness.Policy{})
			if client.calls != 1 {
				t.Fatalf("pulse calls=%d; want one", client.calls)
			}
			if tc.restart {
				if err != tc.err || !errors.Is(err, latch) {
					t.Fatalf("restart error=%v; want original error %v", err, tc.err)
				}
				if !reflect.DeepEqual(evaluation, consumerliveness.Report{}) {
					t.Fatalf("restart latch produced a report: %+v", evaluation)
				}
			} else if err != nil || evaluation.State != tc.state || evaluation.DispatchAdmitted {
				t.Fatalf("evaluation=%+v error=%v; want %s with nil error", evaluation, err, tc.state)
			}
		})
	}
}
