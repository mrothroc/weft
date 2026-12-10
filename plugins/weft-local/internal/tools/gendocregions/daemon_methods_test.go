package main

import (
	"errors"
	"strings"
	"testing"
)

func TestDaemonMethodTableRefusesBeforeWriting(t *testing.T) {
	registrationFailure := errors.New("registration failed")
	for _, tc := range []struct {
		name    string
		methods []string
		err     error
		message string
	}{
		{name: "empty", message: "registered no daemon methods"},
		{name: "registration failure", methods: []string{"partial"}, err: registrationFailure, message: registrationFailure.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output strings.Builder
			err := writeDaemonMethods(&output, func() ([]string, error) { return tc.methods, tc.err })
			if err == nil || !strings.Contains(err.Error(), tc.message) || output.Len() != 0 {
				t.Fatalf("output = %q, error = %v; want no output and %q", &output, err, tc.message)
			}
		})
	}
}

func TestDaemonMethodTableUsesNormalRegistrations(t *testing.T) {
	var output strings.Builder
	if err := writeDaemonMethods(&output, registeredDaemonMethods); err != nil {
		t.Fatal(err)
	}
	last := ""
	rows := strings.Split(strings.TrimSuffix(output.String(), "\n"), "\n")
	if len(rows) <= 2 || rows[0] != "| Wire method |" {
		t.Fatalf("expected table with method rows, got %q", &output)
	}
	for _, row := range rows[2:] {
		method, ok := strings.CutPrefix(row, "| `")
		method, closed := strings.CutSuffix(method, "` |")
		if !ok || !closed || method <= last {
			t.Fatalf("invalid or unsorted row %q after method %q", row, last)
		}
		last = method
	}
	for _, method := range []string{"enqueue", "list_queue", "worker_decline", "worker_hold_workspace_recovery", "worker_lease_lost", "worker_renew"} {
		if !strings.Contains(output.String(), "| `"+method+"` |\n") {
			t.Errorf("missing daemon registration %q", method)
		}
	}
}
