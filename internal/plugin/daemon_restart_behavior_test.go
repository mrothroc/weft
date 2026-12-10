package plugin

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/worker/consumerliveness"
)

type foreignRestartError struct{ required bool }

func (foreignRestartError) Error() string                 { return "foreign restart decision" }
func (e foreignRestartError) DaemonRestartRequired() bool { return e.required }

type restartBehaviorLiveness struct{ err error }

func (restartBehaviorLiveness) ProviderName() string { return "restart-provider" }
func (c restartBehaviorLiveness) LastConsumerPulse(context.Context, string) (daemonproto.WorkerLivenessResult, error) {
	return daemonproto.WorkerLivenessResult{}, c.err
}

// The same foreign method implementation must drive both consumers' verdicts,
// pinning their structural contract without a production dependency on plugin.
func TestDaemonRestartBehaviorMatchesClassifier(t *testing.T) {
	latch := &DaemonBindingsChangedError{Surface: "daemon", Reason: "owner changed"}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"unwrapped", latch, true},
		{"wrapped", fmt.Errorf("route: %w", latch), true},
		{"joined", errors.Join(errors.New("other failure"), latch), true},
		{"typed-nil", (*DaemonBindingsChangedError)(nil), true},
		{"foreign", foreignRestartError{required: true}, true},
		{"wrapped-foreign", fmt.Errorf("route: %w", foreignRestartError{required: true}), true},
		{"false-behavior", foreignRestartError{}, false},
		{"wrapped-false-behavior", fmt.Errorf("route: %w", foreignRestartError{}), false},
		{"ordinary", errors.New("temporary failure"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDaemonRestartRequired(tc.err); got != tc.want {
				t.Fatalf("restart classifier=%t; want %t", got, tc.want)
			}
			evaluation, err := consumerliveness.Evaluate(context.Background(), "/project", restartBehaviorLiveness{err: tc.err}, consumerliveness.Policy{})
			if got := err != nil; got != tc.want {
				t.Fatalf("liveness restart verdict=%t; want %t", got, tc.want)
			}
			if tc.want && (!errors.Is(err, tc.err) || evaluation.State != "") {
				t.Fatalf("liveness must return the original restart error without a report: error=%v report=%+v", err, evaluation)
			}
		})
	}
}
