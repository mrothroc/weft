package executor

import (
	"strings"
	"testing"
)

// TestWorkspaceResultRecoveryErrorNilSafety proves nil receivers and nil inner
// errors format safely instead of panicking or printing <nil>.
func TestWorkspaceResultRecoveryErrorNilSafety(t *testing.T) {
	var nilErr *WorkspaceResultRecoveryError
	if msg := nilErr.Error(); msg == "" || strings.Contains(msg, "<nil>") || strings.Contains(msg, "%!") {
		t.Fatalf("nil receiver message %q", msg)
	}
	if nilErr.Unwrap() != nil {
		t.Fatal("nil receiver unwrap returned non-nil")
	}
	empty := (&WorkspaceResultRecoveryError{RootDir: "/tmp/recovery"}).Error()
	if empty == "" || strings.Contains(empty, "<nil>") || strings.Contains(empty, "%!") {
		t.Fatalf("nil inner error message %q", empty)
	}
	plain := (&WorkspaceResultRecoveryError{}).Error()
	if plain == "" || strings.Contains(plain, "<nil>") || strings.Contains(plain, "%!") {
		t.Fatalf("nil inner/root message %q", plain)
	}
}
