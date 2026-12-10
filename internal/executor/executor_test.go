package executor

import "testing"

// TestEventType asserts each event type's Type() returns the expected
// Action constant. The Event interface (and the Executor.Execute signature)
// has no behavior to test directly — concrete coverage lives in each engine
// adapter under internal/executor/{claude,cliexec,codex,opencode,stdio}/,
// which exercise the full Execute contract end-to-end.
func TestEventType(t *testing.T) {
	cases := []struct {
		name string
		ev   Event
		want Action
	}{
		{"progress", ProgressEvent{}, ActionProgress},
		{"complete", CompleteEvent{}, ActionComplete},
		{"failed", FailedEvent{}, ActionFailed},
		{"escalate", EscalateEvent{}, ActionEscalate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ev.Type(); got != string(tc.want) {
				t.Errorf("Type() = %q, want %q", got, tc.want)
			}
		})
	}
}
