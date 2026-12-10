package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const issuerDeadlineKind = "adhoc_issuer_context_deadline_exceeded"

func TestIssuerContextExpiredParent(t *testing.T) {
	f := newIssuerProcessFixture(t, "", false)
	cmd := newIssuerDeadlineCommand(t, f.root)
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	cmd.SetContext(ctx)
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	err := runIssuerContext(cmd, nil, runtimepath.Capture())
	var typed *issuerContextCommandError
	if !errors.As(err, &typed) || typed.ErrorKind() != issuerDeadlineKind || typed.ErrorCode() != transport.ProtocolCodeTimeout || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("expired parent produced kind %q, code %q, cause %v", safeIssuerContextError(err).ErrorKind(), safeIssuerContextError(err).ErrorCode(), err)
	}
	if _, err := os.Stat(f.trace + ".secret"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expired parent reached provider startup: stat error %v", err)
	}
	var stderr bytes.Buffer
	if err := renderIssuerContextError(&stderr, err); err != nil {
		t.Fatal(err)
	}
	if stdout.Len() != 0 || readIssuerRefusal(t, stderr.Bytes()).ErrorKind() != issuerDeadlineKind {
		t.Errorf("expired parent wrote stdout=%q stderr=%s", &stdout, &stderr)
	}
}

func TestIssuerContextProviderWireTimeout(t *testing.T) {
	f := newIssuerProcessFixture(t, "contract-timeout", false)
	stdout, stderr, err := f.command(t, issuerFixtureID)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || len(stdout) != 0 {
		t.Fatalf("expected exit 1 with empty stdout, got exit=%v stdout=%q", err, stdout)
	}
	if _, err := readIssuerFixtureFile(f.trace + ".deadline"); err != nil {
		t.Fatalf("fixture did not receive the issuer contract: %v", err)
	}
	assertPrivateIssuerDeadline(t, readIssuerRefusal(t, stderr), stderr, f.root)
}

func TestIssuerContextEarlierParentDeadlineOnWire(t *testing.T) {
	f := newIssuerProcessFixture(t, "contract-timeout", false)
	cmd := newIssuerDeadlineCommand(t, f.root)
	want := time.Now().Add(9 * time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), want)
	defer cancel()
	cmd.SetContext(ctx)
	_ = runIssuerContext(cmd, nil, runtimepath.Capture())
	observed, err := readIssuerFixtureFile(f.trace + ".deadline")
	if err != nil || string(observed) != timefmt.Format(want) {
		t.Fatalf("provider got deadline %q, want %q: %v", observed, timefmt.Format(want), err)
	}
}

func TestIssuerContextBudgetAndPublication(t *testing.T) {
	for _, tc := range []struct {
		name         string
		parent, want time.Duration
		failure      error
		kind         string
	}{
		{"earlier parent", time.Second, time.Second, nil, issuerDeadlineKind},
		{"default cap", 0, 10 * time.Second, nil, issuerDeadlineKind},
		{"later parent", time.Minute, 10 * time.Second, nil, issuerDeadlineKind},
		{"unrelated failure at expiry", time.Second, time.Second, errors.New("private failure"), "adhoc_issuer_context_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				cmd := newIssuerDeadlineCommand(t, root)
				if tc.parent != 0 {
					parent, cancel := context.WithTimeout(t.Context(), tc.parent)
					defer cancel()
					cmd.SetContext(parent)
				}
				var stdout bytes.Buffer
				cmd.SetOut(&stdout)
				start := time.Now()
				export := func(ctx context.Context, _, _ string, _ runtimepath.Inputs) (plugin.AdhocIssuerContext, error) {
					if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(start.Add(tc.want)) {
						t.Fatalf("export got deadline %v, want %v", deadline, start.Add(tc.want))
					}
					<-ctx.Done()
					return plugin.AdhocIssuerContext{Version: 1}, tc.failure
				}
				err := runIssuerContextWithExporter(cmd, runtimepath.Capture(), export)
				if err == nil || safeIssuerContextError(err).ErrorKind() != tc.kind || stdout.Len() != 0 {
					t.Fatalf("result after expiration had error=%v stdout=%q, want %s with no output", err, &stdout, tc.kind)
				}
			})
		})
	}
}

func newIssuerDeadlineCommand(t *testing.T, root string) *cobra.Command {
	t.Helper()
	cmd := newAdhocErrorTestCommand(t, issuerContextCmd, nil)
	for name, value := range map[string]string{"plugin": issuerFixtureID, "root": root, "json": "true"} {
		if err := cmd.Flags().Set(name, value); err != nil {
			t.Fatal(err)
		}
	}
	return cmd
}

func TestIssuerContextDeadlineCauseIsPrivate(t *testing.T) {
	const secret = "token=synthetic_issuer_private_marker"
	path := filepath.Join(t.TempDir(), "private-authority")
	cause := fmt.Errorf("could not open %s with %s: %w", path, secret, context.DeadlineExceeded)
	if !strings.Contains(cause.Error(), secret) || !strings.Contains(cause.Error(), path) {
		t.Fatal("fixture did not plant both private values")
	}
	var stderr bytes.Buffer
	if err := renderIssuerContextError(&stderr, cause); err != nil {
		t.Fatal(err)
	}
	public := safeIssuerContextError(cause)
	assertPrivateIssuerDeadline(t, public, stderr.Bytes(), path)
	assertPrivateIssuerDeadline(t, readIssuerRefusal(t, stderr.Bytes()), stderr.Bytes(), path)
}

func TestIssuerContextDeadlineFallbackAndPrecedence(t *testing.T) {
	canceled, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("token=synthetic_issuer_private_marker"))
	for _, tc := range []struct {
		name, kind, code string
		err              error
	}{
		{"canceled", "adhoc_issuer_context_unavailable", "INTERNAL", context.Canceled},
		{"canceled with cause", "adhoc_issuer_context_unavailable", "INTERNAL", canceled.Err()},
		{"unclassified", "adhoc_issuer_context_unavailable", "INTERNAL", errors.New("deadline exceeded while reading private configuration")},
		{"unknown kind", "adhoc_issuer_context_unavailable", "INTERNAL", daemonproto.ErrorWithKind("TIMEOUT", "private", "provider_specific")},
		{"crash", "adhoc_issuer_context_unavailable", "INTERNAL", &transport.ProtocolError{Code: transport.ProtocolCodePluginCrashed}},
		{"absent authority", "adhoc_issuer_authority_absent", "NOT_FOUND", errors.Join(context.DeadlineExceeded, daemonproto.ErrorWithKind("NOT_FOUND", "private", "adhoc_issuer_authority_absent"))},
		{"unsafe authority", "adhoc_issuer_authority_unsafe", "CONFLICT", errors.Join(context.DeadlineExceeded, daemonproto.ErrorWithKind("CONFLICT", "private", "adhoc_issuer_authority_unsafe"))},
		{"restart latch", "daemon_restart_required", "CONFLICT", errors.Join(context.DeadlineExceeded, &plugin.DaemonBindingsChangedError{Reason: "private"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			public := safeIssuerContextError(tc.err)
			if public.ErrorKind() != tc.kind || public.ErrorCode() != tc.code {
				t.Errorf("got %s/%s, want %s/%s", public.ErrorKind(), public.ErrorCode(), tc.kind, tc.code)
			}
			if strings.Contains(public.Message, "private configuration") || strings.Contains(public.Message, "synthetic_issuer_private_marker") {
				t.Error("unclassified cause leaked into the public message")
			}
		})
	}
}

func readIssuerRefusal(t *testing.T, diagnostic []byte) *transport.ProtocolError {
	t.Helper()
	var envelope struct {
		Error *transport.ProtocolError `json:"error"`
	}
	dec := json.NewDecoder(bytes.NewReader(diagnostic))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&envelope); err != nil || envelope.Error == nil {
		t.Fatalf("not one issuer refusal: error=%v stderr=%q", err, diagnostic)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		t.Fatalf("extra stderr after issuer refusal: %v", err)
	}
	return envelope.Error
}

func assertPrivateIssuerDeadline(t *testing.T, public *transport.ProtocolError, diagnostic []byte, path string) {
	t.Helper()
	for _, marker := range []string{"token=synthetic_issuer_private_marker", path} {
		if strings.Contains(public.Error(), marker) || bytes.Contains(diagnostic, []byte(marker)) {
			t.Error("private deadline cause escaped")
		}
	}
	if public.ErrorKind() != issuerDeadlineKind || public.ErrorCode() != transport.ProtocolCodeTimeout || len(public.Details) != 1 {
		t.Errorf("got %s/%s with %d details, want %s/TIMEOUT with only error_kind", public.ErrorKind(), public.ErrorCode(), len(public.Details), issuerDeadlineKind)
	}
	const want = "Ad hoc issuer inspection exceeded its deadline. Check provider startup and store access, then retry."
	if public.Message != want {
		t.Error("deadline message differs from the fixed public description")
	}
}
