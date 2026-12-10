package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type controlledCallerDeadline struct {
	controlledBudgetContext
	deadline time.Time
}

func (c controlledCallerDeadline) Deadline() (time.Time, bool) { return c.deadline, true }

func installControlledHTTPBudget(t *testing.T, transport *HTTPTransport) func() {
	t.Helper()
	expires := make(chan context.CancelCauseFunc, 1)
	transport.timeoutContext = func(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
		if timeout != 25*time.Millisecond {
			t.Errorf("request budget = %s, want 25ms", timeout)
		}
		ctx, cancel := context.WithCancelCause(parent)
		expires <- cancel
		return controlledBudgetContext{ctx}, func() { cancel(context.Canceled) }
	}
	return func() {
		t.Helper()
		select {
		case expire := <-expires:
			expire(context.DeadlineExceeded)
		default:
			t.Error("request did not create its HTTP budget")
		}
	}
}

func TestHTTPRequestBudget(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, phase := range []string{"headers", "body", "error_body"} {
			t.Run(fmt.Sprintf("stream=%t/%s", stream, phase), func(t *testing.T) {
				entered, exited, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					defer close(exited)
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						return
					}
					if phase != "headers" {
						status := http.StatusOK
						if phase == "error_body" {
							status = http.StatusBadGateway
						}
						w.WriteHeader(status)
						if _, err := fmt.Fprint(w, "partial"); err != nil {
							return
						}
						w.(http.Flusher).Flush()
					}
					close(entered)
					select {
					case <-r.Context().Done():
					case <-release:
					}
				}))
				defer server.Close()
				defer close(release)
				transport := NewHTTPTransport(server.URL, WithHTTPRequestTimeout(25*time.Millisecond))
				expire := installControlledHTTPBudget(t, transport)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				result := make(chan error, 1)
				go func() {
					var err error
					if stream {
						_, err = transport.SendStream(ctx, cancelRequest("evaluate_stream"), nil)
					} else {
						_, err = transport.Send(ctx, cancelRequest("evaluate"))
					}
					result <- err
				}()
				select {
				case <-entered:
				case <-time.After(cancellationWatchdog):
					select {
					case err := <-result:
						t.Fatalf("server did not enter withheld phase; request ended: %v", err)
					default:
						t.Fatal("server did not enter withheld phase")
					}
				}
				expire()
				select {
				case err := <-result:
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("request budget error = %v", err)
					}
				case <-time.After(cancellationWatchdog):
					t.Errorf("request budget did not cancel withheld %s", phase)
					cancel()
					<-result
				}
				select {
				case <-exited:
				case <-time.After(cancellationWatchdog):
					t.Error("HTTP request not cancelled at server")
				}
			})
		}
	}
}

func TestHTTPBudgetTokenProvider(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, "event: done\ndata: {\"result\":{}}\n\n")
	}))
	defer server.Close()
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			transport := NewHTTPTransport(server.URL, WithHTTPRequestTimeout(25*time.Millisecond))
			expire := installControlledHTTPBudget(t, transport)
			entered := make(chan struct{})
			called := false
			transport.SetTokenFunc(func(ctx context.Context) (string, error) {
				called = true
				close(entered)
				<-ctx.Done()
				return "", ctx.Err()
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				var err error
				if stream {
					_, err = transport.SendStream(ctx, cancelRequest("evaluate_stream"), nil)
				} else {
					_, err = transport.Send(ctx, cancelRequest("evaluate"))
				}
				result <- err
			}()
			select {
			case <-entered:
			case <-time.After(cancellationWatchdog):
				t.Fatal("token provider did not enter")
			}
			expire()
			err := awaitCancellation(t, result, cancel)
			if !called || !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("token provider escaped budget: called=%t error=%v", called, err)
			}
		})
	}
}

func TestHTTPBudgetManifestWiring(t *testing.T) {
	for _, authenticated := range []bool{false, true} {
		t.Run(fmt.Sprintf("authenticated=%t", authenticated), func(t *testing.T) {
			manifest := &Manifest{Name: "budget-plugin", Version: "1.0.0", Transport: "http", Endpoint: "http://127.0.0.1:1",
				Components: NewComponentMap(map[string]*Component{"gates": {Enabled: true}}),
				Bundle:     &Bundle{Tools: []BundleTool{{Name: "slow-operation", Schema: map[string]interface{}{"type": "object"}, Timeout: "35m"}}},
			}
			if authenticated {
				manifest.Auth = &AuthConfig{Type: "custom", Headers: map[string]string{"X-Fixture": "present"}}
			}
			manager := NewPluginManager()
			if err := manager.Load([]DiscoveredPlugin{{Manifest: manifest, Dir: t.TempDir(), Source: SourceProject}}); err != nil {
				t.Fatal(err)
			}
			plugin, ok := manager.GetPlugin(manifest.Name)
			if !ok {
				t.Fatal("loaded HTTP plugin missing")
			}
			transport := plugin.Transport.(*HTTPTransport)
			want := RecoveryRequestTimeout(manifest)
			if transport.requestTimeout != want {
				t.Fatalf("HTTP manifest budget=%s want=%s", transport.requestTimeout, want)
			}
			before := time.Now()
			ctx, cancel := transport.requestContext(context.Background())
			after := time.Now()
			defer cancel()
			deadline, ok := ctx.Deadline()
			if !ok || deadline.Before(before.Add(want)) || deadline.After(after.Add(want)) {
				t.Errorf("HTTP effective budget does not retain long declaration: %v", deadline)
			}
		})
	}
	if got := NewHTTPTransport("http://127.0.0.1:1").requestTimeout; got != DefaultRecoveryConfig().RequestTimeout {
		t.Errorf("standalone HTTP floor=%s", got)
	}
}

func TestHTTPBudgetPositiveControl(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fixture/evaluate/stream" {
			_, _ = fmt.Fprint(w, "event: done\ndata: {\"type\":\"response\",\"result\":{}}\n\n")
		} else {
			_, _ = fmt.Fprint(w, `{}`)
		}
	}))
	defer server.Close()
	transport := NewHTTPTransport(server.URL)
	if _, err := transport.Send(context.Background(), cancelRequest("evaluate")); err != nil {
		t.Fatal(err)
	}
	if _, err := transport.SendStream(context.Background(), cancelRequest("evaluate_stream"), nil); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPBudgetCallerBounds(t *testing.T) {
	for _, stream := range []bool{false, true} {
		for _, deadline := range []bool{false, true} {
			t.Run(fmt.Sprintf("stream=%t/deadline=%t", stream, deadline), func(t *testing.T) {
				transport := NewHTTPTransport("http://127.0.0.1:1", WithHTTPRequestTimeout(time.Hour))
				caller, cancel := context.WithCancel(context.Background())
				if deadline {
					cancel()
					parent, expire := context.WithCancelCause(context.Background())
					caller = controlledCallerDeadline{controlledBudgetContext{parent}, time.Now().Add(25 * time.Millisecond)}
					cancel = func() { expire(context.DeadlineExceeded) }
				}
				defer cancel()
				entered := make(chan context.Context, 1)
				transport.SetTokenFunc(func(ctx context.Context) (string, error) {
					entered <- ctx
					<-ctx.Done()
					return "", ctx.Err()
				})
				result := make(chan error, 1)
				go func() {
					var err error
					if stream {
						_, err = transport.SendStream(caller, cancelRequest("evaluate_stream"), nil)
					} else {
						_, err = transport.Send(caller, cancelRequest("evaluate"))
					}
					result <- err
				}()
				select {
				case bounded := <-entered:
					got, ok := bounded.Deadline()
					want, earlier := caller.Deadline()
					if !ok || earlier && !got.Equal(want) {
						t.Errorf("effective deadline=%v want caller=%v", got, want)
					}
				case <-time.After(cancellationWatchdog):
					t.Fatal("token provider did not receive request context")
				}
				want := context.DeadlineExceeded
				cancel()
				if !deadline {
					want = context.Canceled
				}
				if err := awaitCancellation(t, result, cancel); !errors.Is(err, want) {
					t.Errorf("caller bound lost: %v", err)
				}
			})
		}
	}
}
