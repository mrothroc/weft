package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/auth"
)

type lateAuthTransport struct {
	*authClientMockTransport
	after func(string)
}

func (t *lateAuthTransport) Send(ctx context.Context, r *Request) (*Response, error) {
	resp, err := t.authClientMockTransport.Send(ctx, r)
	if t.after != nil {
		t.after(r.Method)
	}
	return resp, err
}

func lateSuccessContext(t *testing.T, cause error) (context.Context, func()) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	t.Cleanup(func() { cancel(context.Canceled) })
	return controlledBudgetContext{ctx}, func() { cancel(cause) }
}

func TestMetaLateSuccessSkipsWrites(t *testing.T) {
	for _, boundary := range []string{"directory", "file"} {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
			t.Run(boundary+"/"+cause.Error(), func(t *testing.T) {
				ctx, expire := lateSuccessContext(t, cause)
				var logs bytes.Buffer
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
				t.Cleanup(func() { slog.SetDefault(previous) })
				transport := NewEmbeddedTransport()
				var invocationCtx context.Context
				_ = transport.RegisterHandler("meta", "workflow", func(callCtx context.Context, _ json.RawMessage) (json.RawMessage, error) {
					invocationCtx = callCtx
					if boundary == "directory" {
						expire()
						awaitBackstopSignal(t, callCtx.Done())
					}
					return json.Marshal("name: retained-workflow\n")
				})
				root := t.TempDir()
				mkdirCalls := 0
				mkdir := func(path string, mode os.FileMode) error {
					mkdirCalls++
					err := os.MkdirAll(path, mode)
					expire()
					awaitBackstopSignal(t, invocationCtx.Done())
					return err
				}
				extractMetaWorkflow(ctx, transport, "late-plugin", root, mkdir)
				if boundary == "directory" && mkdirCalls != 0 {
					t.Fatalf("directory effect started after expiry: %d", mkdirCalls)
				}
				if _, err := os.Stat(filepath.Join(root, ".weft", "workflows", "late-plugin.yaml")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("workflow write was not skipped: %v", err)
				}
				if !strings.Contains(logs.String(), "workflow response received successfully; file write skipped") || strings.Contains(logs.String(), "request failed") {
					t.Fatalf("missing successful retrieval/skipped write report: %s", logs.String())
				}
			})
		}
	}
}

func lateLoginClient(t *testing.T, after func(string)) *PluginAuthClient {
	t.Helper()
	transport := &lateAuthTransport{authClientMockTransport: &authClientMockTransport{responses: map[string]json.RawMessage{
		"login_begin":    mustMarshalJSON(t, loginBeginResult{LoginURL: "https://example.test/login", SessionHandle: "setup-handle"}),
		"login_complete": mustMarshalAuthSession(t, auth.Session{IDToken: "actual-session", Email: "user@example.test"}),
	}}, after: after}
	return NewPluginAuthClient(newAuthClientTestRouter(transport), "")
}

func TestAuthLateSetupSkipsFollowOns(t *testing.T) {
	for _, boundary := range []string{"browser", "completion", "completed-session"} {
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
			t.Run(boundary+"/"+cause.Error(), func(t *testing.T) {
				ctx, expire := lateSuccessContext(t, cause)
				opened, completed := 0, 0
				client := lateLoginClient(t, func(method string) {
					if method == "login_begin" && boundary == "browser" {
						expire()
					}
					if method == "login_complete" {
						completed++
						if boundary == "completed-session" {
							expire()
						}
					}
				})
				restore := stubLoginSeams(true, func(string) error {
					opened++
					if boundary == "completion" {
						expire()
					}
					return nil
				})
				t.Cleanup(restore)
				var output bytes.Buffer
				session, err := client.Login(ctx, &output)
				if err != nil {
					t.Fatalf("late success became error: %v", err)
				}
				if boundary == "completed-session" {
					if session == nil || session.IDToken != "actual-session" || strings.Contains(output.String(), "skipped") {
						t.Fatalf("actual session success lost: %v %s", session, output.String())
					}
					return
				}
				if session != nil || completed != 0 {
					t.Fatalf("unwanted follow-on/session: completed=%d session=%v", completed, session)
				}
				if boundary == "browser" && opened != 0 {
					t.Fatalf("browser opened after expiry: %d", opened)
				}
				if boundary == "completion" && opened != 1 {
					t.Fatalf("live browser open count=%d", opened)
				}
				for _, text := range []string{"Login setup succeeded", "skipped", "No authenticated session was returned", "https://example.test/login"} {
					if !strings.Contains(output.String(), text) {
						t.Fatalf("missing %q in %s", text, output.String())
					}
				}
			})
		}
	}
}

type failedSkipWriter struct {
	cause  error
	short  bool
	prefix bool
}

func (w failedSkipWriter) Write(p []byte) (int, error) {
	if w.prefix && !bytes.Contains(p, []byte("skipped")) {
		return len(p), nil
	}
	if w.short {
		return len(p) / 2, nil
	}
	return 0, w.cause
}

func TestAuthLateSetupReportingFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		writer failedSkipWriter
		cause  error
	}{
		{"failed", failedSkipWriter{cause: io.ErrClosedPipe}, io.ErrClosedPipe},
		{"after-prefix", failedSkipWriter{cause: io.ErrClosedPipe, prefix: true}, io.ErrClosedPipe},
		{"short", failedSkipWriter{short: true}, io.ErrShortWrite},
		{"context-like-writer", failedSkipWriter{cause: context.Canceled}, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, expire := lateSuccessContext(t, context.DeadlineExceeded)
			opened, completed := 0, 0
			client := lateLoginClient(t, func(method string) {
				if method == "login_begin" {
					expire()
				}
				if method == "login_complete" {
					completed++
				}
			})
			restore := stubLoginSeams(true, func(string) error { opened++; return nil })
			t.Cleanup(restore)
			session, err := client.Login(ctx, tc.writer)
			var classified interface{ ErrorKind() string }
			if session != nil || !errors.As(err, &classified) || classified.ErrorKind() != "login_continuation_report_failed" || !errors.Is(err, tc.cause) {
				t.Fatalf("want distinct reporting failure preserving setup and writer cause; got (%v, %v)", session, err)
			}
			if !strings.Contains(err.Error(), "login_begin succeeded") || !strings.Contains(err.Error(), "skipped") || strings.Contains(err.Error(), "setup-handle") {
				t.Fatalf("lost or leaked setup evidence: %v", err)
			}
			if opened != 0 || completed != 0 {
				t.Fatalf("report failure started effects: %d/%d", opened, completed)
			}
		})
	}
}

// Record actual outbound calls, including failed calls, rather than testing an
// ID helper independently of its production consumers.
type invocationIDTransport struct {
	Transport
	mu  sync.Mutex
	ids []string
}

func (t *invocationIDTransport) Send(_ context.Context, req *Request) (*Response, error) {
	t.mu.Lock()
	t.ids = append(t.ids, req.RequestID)
	t.mu.Unlock()
	return nil, &ProtocolError{Code: "REFUSED", Message: "fixture refusal"}
}

func TestInvocationIDsFreshAcrossCalls(t *testing.T) {
	for _, kind := range []string{"issuer", "resource-query", "resource-get", "meta-skill", "meta-workflow"} {
		t.Run(kind, func(t *testing.T) {
			transport := &invocationIDTransport{}
			manager := NewPluginManager()
			manager.InsertTestPlugin("id-fixture", &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: &Manifest{Name: "id-fixture"}, Source: SourceUser}, Transport: transport, State: StateActive, ActiveComps: map[string]bool{"daemon": true, "resources": true}})
			router := NewComponentRouter(manager)
			root := t.TempDir()
			call := func() {
				switch kind {
				case "issuer":
					_, _ = (&AdhocIssuerInspection{router: router}).Contract(context.Background())
				case "resource-query":
					_, _ = (&ResourceRouterAdapter{Router: router}).Query(context.Background(), json.RawMessage(`{}`))
				case "resource-get":
					_, _ = (&ResourceRouterAdapter{Router: router}).Get(context.Background(), "resource")
				case "meta-skill":
					_, _ = QueryMetaSkill(context.Background(), transport, "id-fixture")
				case "meta-workflow":
					ExtractMetaWorkflow(context.Background(), transport, "id-fixture", root)
				}
			}
			call()
			call()
			var concurrent sync.WaitGroup
			concurrent.Add(2)
			for range 2 {
				go func() { defer concurrent.Done(); call() }()
			}
			concurrent.Wait()
			if len(transport.ids) != 4 {
				t.Fatalf("outbound invocation count=%d", len(transport.ids))
			}
			seen := map[string]bool{}
			for _, id := range transport.ids {
				if _, err := uuid.Parse(id); err != nil || seen[id] {
					t.Fatalf("invocation ID not fresh UUID: %q (%v)", id, err)
				}
				seen[id] = true
			}
		})
	}
}
