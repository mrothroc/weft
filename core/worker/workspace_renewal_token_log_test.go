package worker

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
)

// renewalWriteFailure mimics the real write-failure error the managed worktree
// provisioner returns: it wraps the underlying write cause and exposes the
// workspace root so logWorkspaceRenewalWriteFailure can extract it. It
// deliberately never carries the lease token, matching the production path.
type renewalWriteFailure struct {
	root  string
	cause error
}

func (e *renewalWriteFailure) Error() string         { return e.cause.Error() }
func (e *renewalWriteFailure) Unwrap() error         { return e.cause }
func (e *renewalWriteFailure) WorkspaceRoot() string { return e.root }

// TestWorkspaceRenewalWriteFailureLogRedactsLeaseToken proves the renewal
// warning never renders the bearer lease token through either the text or the
// JSON handler. A LeaseRef.Token is a bearer credential for lease authority;
// only the LeaseID fingerprint and the generation may appear. The pre-fix code
// logged "token", ref.Token and failed this test through both handlers.
func TestWorkspaceRenewalWriteFailureLogRedactsLeaseToken(t *testing.T) {
	const sentinel = "sentinel-lease-token-9d3f0b7c-do-not-log"
	ref := executor.LeaseRef{Token: sentinel, Generation: "generation-17"}
	err := &renewalWriteFailure{
		root:  "/worktrees/managed/abc/tree",
		cause: errors.New("write worktree record: permission denied"),
	}

	handlers := map[string]func(io.Writer) slog.Handler{
		"text": func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) },
		"json": func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) },
	}
	for name, newHandler := range handlers {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(newHandler(&buf)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			logWorkspaceRenewalWriteFailure(ref, err)
			out := buf.String()
			if out == "" {
				t.Fatal("expected the renewal warning to be emitted")
			}
			if strings.Contains(out, sentinel) {
				t.Fatalf("renewal warning leaked the lease token:\n%s", out)
			}
			if !strings.Contains(out, LeaseID(ref)) {
				t.Fatalf("renewal warning is missing the non-secret lease fingerprint:\n%s", out)
			}
			if !strings.Contains(out, ref.Generation) {
				t.Fatalf("renewal warning is missing the lease generation:\n%s", out)
			}
		})
	}
}
