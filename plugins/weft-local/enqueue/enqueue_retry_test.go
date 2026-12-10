package enqueue_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
	services "wefthq.dev/weft/plugins/weft-local/servicetest"
)

func TestLegacyJournalProtocolUnknownRetryOneRow(t *testing.T) {
	for _, mode := range []string{"lost_ack", "lost_cancelled_reply", "malformed_ack", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			f := newReceiptHostFixture(t, false)
			store, root := f.store, f.root
			var requests []dispatch.EnqueueRequest
			var cancelSubmission context.CancelFunc
			reads, acceptedReads := 0, 0
			invoke := func(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
				if method != hostproto.MethodEnqueue {
					raw, err := f.invoke(ctx, method, params)
					if method == daemonproto.MethodDispatchLifecycleRead && err == nil {
						reads++
						out, e := daemonproto.DecodeDispatchLifecycleReadResult(raw)
						if e != nil {
							return nil, e
						}
						if out.Phase == "accepted" {
							acceptedReads++
							if mode == "conflict" {
								// Guarded enqueue acceptance: corrupted binding evidence cannot attest the frozen run.
								out.Binding.RunID = "different-run"
								return json.Marshal(out)
							}
						}
					}
					return raw, err
				}
				envelope, err := hostproto.DecodeGuardedEnqueueParams(params)
				if err != nil {
					return nil, err
				}
				var request dispatch.EnqueueRequest
				if err := json.Unmarshal(envelope.Request, &request); err != nil {
					return nil, err
				}
				requests = append(requests, request)
				raw, err := f.invoke(ctx, method, params)
				if err == nil && len(requests) == 1 {
					switch mode {
					case "lost_ack":
						return nil, context.DeadlineExceeded
					case "lost_cancelled_reply":
						cancelSubmission()
						return nil, &transport.ProtocolError{Code: transport.ProtocolCodeTimeout, Message: "reply lost after acceptance"}
					case "malformed_ack":
						return json.RawMessage(`{}`), nil
					case "conflict":
						// Guarded enqueue acceptance: a changed body under the accepted binding is a real provider conflict.
						request.TaskSpec = json.RawMessage(`{"changed":true}`)
						envelope.Request, err = json.Marshal(request)
						if err != nil {
							return nil, err
						}
						envelope.RequestDigest, err = daemonproto.DispatchRequestDigest(envelope.Request)
						if err != nil {
							return nil, err
						}
						changed, e := json.Marshal(envelope)
						if e != nil {
							return nil, e
						}
						requests = append(requests, request)
						return f.invoke(ctx, method, changed)
					}
				}
				return raw, err
			}
			queue := mcp.NewProtocolEnqueuer(invoke, func() []string { return []string{"engine"} })
			when := time.Now().UTC()
			deps := dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: root, Enqueuer: queue, Now: func() time.Time { return when }, WorkSessionBeginner: sqliteWorkSessionBeginner{svc: services.NewWorkSessionService(store)}}
			input := dispatch.EnqueueInput{TaskID: f.taskID, Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine"}
			var first dispatch.EnqueueOutcome
			var original []string
			for attempt := 0; attempt < 3; attempt++ {
				prepared, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
				if err != nil {
					t.Fatal(err)
				}
				submitCtx, stop := context.WithCancel(t.Context())
				cancelSubmission = stop
				out, err := prepared.Submit(submitCtx)
				stop()
				prepared.FinalizeSession(t.Context())
				if attempt == 0 {
					if err == nil || out.SubmissionOutcome != dispatch.SubmissionUnknown || out.Status != "submission_unknown" || out.SubmissionError == "" {
						t.Fatalf("attempt=%d out=%+v err=%v", attempt, out, err)
					}
					if mode == "conflict" {
						var protocol *transport.ProtocolError
						if !errors.As(err, &protocol) || protocol.Code != transport.ProtocolCodeConflict {
							t.Fatalf("real conflict lost: %v", err)
						}
					} else if mode == "lost_ack" && !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("lost deadline cause: %v", err)
					}
				} else if (mode == "conflict" && (err == nil || out.SubmissionOutcome != dispatch.SubmissionUnknown)) || (mode != "conflict" && (err != nil || out.SubmissionOutcome != dispatch.SubmissionAccepted)) {
					t.Fatalf("retry=%+v err=%v", out, err)
				}
				if attempt == 0 {
					first = out
					input.AdmissionKey = out.AdmissionKey
				} else if out.RunID != first.RunID || out.SessionID != first.SessionID || out.DispatchedAt != first.DispatchedAt {
					t.Fatalf("retry changed admission: %+v -> %+v", first, out)
				}
				var rows, sessions int
				if err := store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM task_queue").Scan(&rows); err != nil {
					t.Fatal(err)
				}
				if err := store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM work_sessions").Scan(&sessions); err != nil {
					t.Fatal(err)
				}
				var status string
				if err := store.DB().QueryRowContext(t.Context(), "SELECT status FROM work_sessions WHERE id=?", first.SessionID).Scan(&status); err != nil {
					t.Fatal(err)
				}
				if rows != 1 || sessions != 1 || status != "active" {
					t.Fatalf("attempt=%d rows=%d sessions=%d status=%s", attempt, rows, sessions, status)
				}
				snapshot := make([]string, 6)
				if err := store.DB().QueryRowContext(t.Context(), "SELECT id,task_spec,admission_key,run_id,dispatched_at,admission_digest FROM task_queue").Scan(&snapshot[0], &snapshot[1], &snapshot[2], &snapshot[3], &snapshot[4], &snapshot[5]); err != nil {
					t.Fatal(err)
				}
				if attempt == 0 {
					original = snapshot
				} else if !reflect.DeepEqual(snapshot, original) {
					t.Fatalf("retry mutated accepted row: %v -> %v", original, snapshot)
				}
				when = when.Add(time.Hour)
			}
			// Exact reconciliation state machine: retained acceptance is read, never resubmitted; invalid binding evidence remains unknown.
			wantCalls, wantAcceptedReads := 1, 1
			if mode == "conflict" {
				wantCalls, wantAcceptedReads = 2, 2
			}
			if len(requests) != wantCalls || acceptedReads != wantAcceptedReads || reads < acceptedReads || f.effects("acceptance") != 1 {
				t.Fatalf("receipt reconciliation calls=%d reads=%d accepted_reads=%d", len(requests), reads, acceptedReads)
			}
			t.Logf("%s: submissions=%d queue_rows=1 active_sessions=1; accepted row unchanged", mode, len(requests))
		})
	}
}

type safetyProviderQueue struct {
	*dispatch.LocalEnqueuer
	lifecycle daemonproto.DispatchLifecycleBackend
	reject    bool
	calls     int
}

func (q *safetyProviderQueue) LifecycleBackend(context.Context) (daemonproto.DispatchLifecycleBackend, error) {
	return q.lifecycle, nil
}
func (q *safetyProviderQueue) SubmitGuarded(ctx context.Context, p hostproto.EnqueueParams) (hostproto.EnqueueResult, error) {
	q.calls++
	if q.reject {
		return hostproto.EnqueueResult{}, &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: errors.New("pre-acceptance rejection")}
	}
	return q.LocalEnqueuer.SubmitGuarded(ctx, p)
}
func TestLegacyJournalCrossKeySessionDisposition(t *testing.T) {
	for _, redispatch := range []bool{false, true} {
		for _, order := range []string{"accepted-first", "rejection-first", "bound-before-rejection"} {
			t.Run(fmt.Sprintf("%v/%s", redispatch, order), func(t *testing.T) {
				f := newReceiptHostFixture(t, redispatch)
				store := f.store
				q := &safetyProviderQueue{LocalEnqueuer: f.deps.Enqueuer.(*dispatch.LocalEnqueuer), lifecycle: mcp.NewProtocolLifecycleBackend(f.invoke)}
				d := f.deps
				d.Enqueuer = q

				type prepared struct {
					submit   func() (string, error)
					finalize func(context.Context)
				}
				prepare := func(d dispatch.Deps, key string) (prepared, error) {
					svc := dispatch.NewService(d)
					if redispatch {
						p, e := svc.PrepareRedispatch(t.Context(), dispatch.RedispatchInput{TaskID: f.taskID, Model: "model", Executor: "engine", AdmissionKey: key}, dispatch.ConfigSnapshot{})
						if e != nil {
							return prepared{}, e
						}
						return prepared{func() (string, error) { o, e := p.Submit(t.Context()); return o.SessionID, e }, p.FinalizeSession}, nil
					}
					p, e := svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: f.taskID, Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: key}, dispatch.ConfigSnapshot{})
					if e != nil {
						return prepared{}, e
					}
					return prepared{func() (string, error) { o, e := p.Submit(t.Context()); return o.SessionID, e }, p.FinalizeSession}, nil
				}
				a, e := prepare(d, "a")
				if e != nil {
					t.Fatal(e)
				}
				var ownerSession, ownerToken string
				if err := store.DB().QueryRow("SELECT session_id,ownership_token FROM dispatch_session_reservations WHERE state IN ('reserved','bound')").Scan(&ownerSession, &ownerToken); err != nil {
					t.Fatal(err)
				}
				entered, release := make(chan struct{}), make(chan struct{})
				pause := func(method string, _ json.RawMessage) {
					if method == daemonproto.MethodWorkSessionReserve {
						close(entered)
						<-release
					}
				}
				if order == "accepted-first" {
					f.before = pause
				} else {
					f.after = pause
				}
				type result struct {
					p prepared
					e error
				}
				done := make(chan result, 1)
				go func() { b, e := prepare(d, "b"); done <- result{b, e} }()
				select {
				case <-entered:
				case <-time.After(10 * time.Second):
					t.Fatal("competitor did not reach reservation barrier")
				}
				var session string
				checkRefused := func(b result) {
					t.Helper()
					var pe *transport.ProtocolError
					// Exclusive preliminary ownership (AC8): a competing preparation never receives or shares the owner's session.
					if b.e == nil || !errors.As(b.e, &pe) || pe.ErrorKind() != daemonproto.ErrorKindSessionReserved {
						if b.e == nil {
							b.p.finalize(t.Context())
						}
						t.Fatalf("want typed exclusive-reservation refusal: %v", b.e)
					}
				}
				if order == "accepted-first" {
					session, e = a.submit()
					close(release)
					checkRefused(<-done)
					if e != nil {
						t.Fatal(e)
					}
				} else {
					if order == "bound-before-rejection" {
						close(release)
						checkRefused(<-done)
					}
					q.reject = true
					session, e = a.submit()
					a.finalize(t.Context())
					if e == nil {
						t.Fatal("rejection lost")
					}
					q.reject = false
					if order == "rejection-first" {
						close(release)
						checkRefused(<-done)
					}
				}
				f.before, f.after = nil, nil
				var retainedSession, retainedToken string
				if err := store.DB().QueryRow("SELECT session_id,ownership_token FROM dispatch_session_reservations WHERE session_id=?", ownerSession).Scan(&retainedSession, &retainedToken); err != nil {
					t.Fatal(err)
				}
				// Exclusive preliminary ownership (AC8): competitors cannot change the first owner's proof, even across acceptance or cleanup.
				if retainedSession != ownerSession || retainedToken != ownerToken {
					t.Fatal("competitor stole owner proof")
				}
				if order != "accepted-first" {
					fresh, e := prepare(d, "b")
					if e != nil {
						t.Fatal(e)
					}
					next, e := fresh.submit()
					fresh.finalize(t.Context())
					if e != nil || next == session {
						t.Fatalf("fresh session=%s old=%s error=%v", next, session, e)
					}
					var token string
					if e = store.DB().QueryRow("SELECT ownership_token FROM dispatch_session_reservations WHERE session_id=?", next).Scan(&token); e != nil {
						t.Fatal(e)
					}
					// Exclusive preliminary ownership (AC8): authorized abandon permits a fresh session and a fresh token only.
					if token == ownerToken || token == "" {
						t.Fatal("successor reused owner token")
					}
				}

				var rows int
				if e := store.DB().QueryRow("SELECT count(*) FROM task_queue").Scan(&rows); e != nil || rows != 1 {
					t.Fatalf("rows=%d err=%v", rows, e)
				}

				var payload string
				if err := store.DB().QueryRow("SELECT task_spec FROM task_queue").Scan(&payload); err != nil {
					t.Fatal(err)
				}
				var active string
				if err := store.DB().QueryRow("SELECT id FROM work_sessions WHERE status='active'").Scan(&active); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(payload, active) {
					t.Fatalf("accepted payload does not bind active session %s: %s", active, payload)
				}
				if order != "accepted-first" && strings.Contains(payload, session) {
					t.Fatal("accepted payload binds abandoned session")
				}

			})
		}
	}
}
