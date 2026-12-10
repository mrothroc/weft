package gateevidence_test

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/internal/docregions/docregionstest"
	"wefthq.dev/weft/plugins/weft-local/pluginserver/internal/servertest"
)

// Keep the first permit's notification stream open: fresh probes must enforce
// authority even before an asynchronous revocation notification reaches it.
// This fixture uses the production authenticated codec and transport framing.
func docsBoundaryVerifier(t *testing.T, decide func(int) string) (coreplugin.LeaseRootBootstrap, *atomic.Int32) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "weft-recheck-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	listener, err := net.Listen("unix", filepath.Join(dir, "verify.sock"))
	if err != nil {
		t.Fatal(err)
	}
	random := func() string {
		value, err := coreplugin.LeaseRootRandom()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	b := coreplugin.LeaseRootBootstrap{Address: listener.Addr().String(), Secret: random(), Incarnation: random(), Audience: "boundary"}
	var calls atomic.Int32
	var mu sync.Mutex
	connections := map[net.Conn]bool{}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			connections[conn] = true
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = conn.Close(); mu.Lock(); delete(connections, conn); mu.Unlock() }()
				_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
				raw, err := transport.NewReader(conn).ReadFrame()
				if err != nil {
					t.Error(err)
					return
				}
				var req transport.Request
				if err := json.Unmarshal(raw, &req); err != nil {
					t.Error(err)
					return
				}
				var query coreplugin.LeaseRootQuery
				if err := coreplugin.DecodeLeaseRootMessage(req.Params, b.Secret, "request", &query); err != nil {
					t.Error(err)
					return
				}
				reason := decide(int(calls.Add(1)))
				frame := coreplugin.LeaseRootPermitFrame{Query: query, Sequence: 1, Remaining: int64(time.Minute), Reason: reason}
				encoded, err := coreplugin.EncodeLeaseRootMessage(b.Secret, "response", frame)
				if err != nil {
					t.Error(err)
					return
				}
				if err := transport.NewWriter(conn).WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: req.RequestID, Result: encoded}); err != nil {
					t.Error(err)
					return
				}
				if reason == "" {
					_, _ = io.Copy(io.Discard, conn)
				}
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		for conn := range connections {
			_ = conn.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	return b, &calls
}

func TestDocsCurrentRecheckBoundaries(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, phase := range []string{"before_generator", "during_generator", "after_generator"} {
		t.Run(phase, func(t *testing.T) {
			project, root := t.TempDir(), t.TempDir()
			seedDocsWorkspace(t, root, true)
			observation := filepath.Join(root, "generator-root")
			revoked := filepath.Join(root, "authority-revoked")
			if phase == "during_generator" {
				docregionstest.WriteGenerator(t, root, "generate.sh", "#!/bin/sh\npwd > generator-root\ntouch authority-revoked\nprintf 'current\\n'\ntouch generator-finished\n")
			}
			b, calls := docsBoundaryVerifier(t, func(call int) string {
				if call == 1 {
					return ""
				} // Initial Verify must succeed.
				if phase == "before_generator" {
					return "lease_root_revoked"
				}
				if phase == "during_generator" {
					if _, err := os.Stat(revoked); err == nil {
						return "lease_root_revoked"
					}
					return ""
				}
				if call >= 3 {
					// This fresh probe begins only after docregions.Verify returns.
					if _, err := os.Stat(observation); err != nil {
						t.Error("post-generator probe preceded generator execution")
					}
					return "lease_root_expired"
				}
				return ""
			})
			for key, value := range b.Environment() {
				t.Setenv(key, value)
			}
			reference, err := coreplugin.LeaseRootRandom()
			if err != nil {
				t.Fatal(err)
			}
			value := coreplugin.LeaseRootContext{Version: 1, Reference: reference, HostIncarnation: b.Incarnation, Audience: b.Audience, LeaseRootCorrelation: coreplugin.LeaseRootCorrelation{RunID: "run", ExecutionID: "execution", TaskID: "task"}}
			evidence, _ := json.Marshal(map[string]string{"root": root, "task_id": "task"})
			params, _ := json.Marshal(map[string]any{"gate_name": "docs_current", "evidence_json": string(evidence), "lease_root_context": value})
			response := servertest.StdioRoundtrip(t, servertest.NewServer(t, project), "gates", "evaluate", params)
			if response.Error == nil || !strings.Contains(response.Error.Message, "lease_root_") {
				t.Fatalf("authority invalidated %s but gate did not refuse: error=%v result=%s", phase, response.Error, response.Result)
			}
			if calls.Load() < 2 {
				t.Fatal("initial Verify refused instead of reaching a fresh probe")
			}
			_, ran := os.Stat(observation)
			if phase == "before_generator" && !os.IsNotExist(ran) {
				t.Fatal("pre-generator recheck skipped: revoked authority executed generator")
			}
			if phase != "before_generator" && ran != nil {
				t.Fatalf("generator was not reached: %v", ran)
			}
			if phase == "during_generator" {
				if _, err := os.Stat(filepath.Join(root, "generator-finished")); err != nil {
					t.Fatal("generator did not finish after revoking authority")
				}
			}
		})
	}
}
