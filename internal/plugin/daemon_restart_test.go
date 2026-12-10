package plugin

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsDaemonRestartRequired(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		want bool
	}{
		{"unwrapped", &DaemonBindingsChangedError{Surface: "daemon", Reason: "owner changed"}, true},
		{"wrapped", fmt.Errorf("route: %w", &DaemonBindingsChangedError{Surface: "daemon", Reason: "owner changed"}), true},
		{"nil", nil, false},
		{"unrelated", errors.New("temporary failure"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsDaemonRestartRequired(tt.err); got != tt.want {
				t.Fatalf("IsDaemonRestartRequired(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}

func TestDaemonBindingsChangedError_Message(t *testing.T) {
	err := &DaemonBindingsChangedError{Surface: "worker lanes", NewOwner: "next-owner", Reason: "owner changed"}
	want := "daemon dependencies changed: surface worker lanes; old owner <none>; new owner next-owner; owner changed; restart the daemon"
	if got := err.Error(); got != want {
		t.Fatalf("binding latch error = %q, want %q", got, want)
	}
}
