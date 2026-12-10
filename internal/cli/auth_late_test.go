package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/auth"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
)

type skippedBrowserClient struct {
	*mockAuthClient
	reportErr error
}

func (c *skippedBrowserClient) Login(_ context.Context, out io.Writer) (*auth.Session, error) {
	if c.reportErr != nil {
		return nil, c.reportErr
	}
	_, err := io.WriteString(out, "Login setup succeeded. Browser opening and login_complete skipped because the request context is done. No authenticated session was returned.\n")
	return nil, err
}

type setupReportFailure struct{}

func (setupReportFailure) Error() string {
	return "login_begin succeeded; browser and login_complete skipped; could not report skipped continuation"
}
func (setupReportFailure) ErrorKind() string { return "login_continuation_report_failed" }

func TestAuthLoginSkippedContinuation(t *testing.T) {
	for _, failReport := range []bool{false, true} {
		t.Run(fmt.Sprint(failReport), func(t *testing.T) {
			old := authSourceFactory
			t.Cleanup(func() { authSourceFactory = old })
			var reportErr error
			if failReport {
				reportErr = setupReportFailure{}
			}
			client := &skippedBrowserClient{mockAuthClient: &mockAuthClient{}, reportErr: reportErr}
			authSourceFactory = func(context.Context) (authSource, error) { return &mockAuthSource{mgr: client, hasPlugin: true}, nil }
			if err := authLoginCmd.Flags().Set("token", ""); err != nil {
				t.Fatal(err)
			}
			output, err := captureConfigStdout(t, func() (err error) {
				defer func() {
					if p := recover(); p != nil {
						err = fmt.Errorf("nil-session result panicked: %v", p)
					}
				}()
				return authLoginCmd.RunE(authLoginCmd, nil)
			})
			if failReport {
				var kind interface{ ErrorKind() string }
				if !errors.As(err, &kind) || kind.ErrorKind() != "login_continuation_report_failed" || strings.Contains(err.Error(), "login failed") || commandExitCode(err) == 0 {
					t.Fatalf("reporting failure was lost/reclassified: %v", err)
				}
			} else if err != nil || !strings.Contains(output, "Login setup succeeded") || !strings.Contains(output, "skipped") {
				t.Fatalf("reported setup success lost: %v %s", err, output)
			}
			if strings.Contains(output, "Logged in") {
				t.Fatalf("fabricated authenticated session: %s", output)
			}
		})
	}
}

type credentialIDRouter struct {
	mu  sync.Mutex
	ids []string
}

func (r *credentialIDRouter) RouteComponent(_ context.Context, _ string, req *plugin.Request) (*plugin.Response, error) {
	r.mu.Lock()
	r.ids = append(r.ids, req.RequestID)
	r.mu.Unlock()
	return nil, &plugin.ProtocolError{Code: "REFUSED", Message: "fixture refusal"}
}
func TestExecutionCredentialInvocationIDsFresh(t *testing.T) {
	router := &credentialIDRouter{}
	binding := plugin.ComponentBinding{Owner: "fixture", TransportKind: "stdio", Capabilities: []plugin.CapabilityDecl{{Name: coreplugin.ExecutionCredentialCapability}}}
	call := func() {
		_, _ = requestExecutionCredential(context.Background(), router, binding, coreplugin.ExecutionCredentialRequest{Version: 1, ScopeID: "scope", SubjectID: "subject", TTLSeconds: 60})
	}
	call()
	call()
	var concurrent sync.WaitGroup
	concurrent.Add(2)
	for range 2 {
		go func() { defer concurrent.Done(); call() }()
	}
	concurrent.Wait()
	if len(router.ids) != 4 {
		t.Fatalf("credential call count=%d", len(router.ids))
	}
	seen := map[string]bool{}
	for _, id := range router.ids {
		if _, err := uuid.Parse(id); err != nil || seen[id] {
			t.Fatalf("credential ID not fresh UUID: %q (%v)", id, err)
		}
		seen[id] = true
	}
}
