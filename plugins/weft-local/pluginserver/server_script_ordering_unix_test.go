//go:build unix

package pluginserver

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"wefthq.dev/weft/core/gate"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

func TestServerScriptRunnerDoesNotBlockProcessRecords(t *testing.T) {
	for _, surface := range []string{"gates", "workflows"} {
		t.Run(surface, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv(gateScriptRootEnv, root)
			openFIFO := func(name string) *os.File {
				t.Helper()
				path := filepath.Join(root, name)
				if err := unix.Mkfifo(path, 0600); err != nil {
					t.Fatal(err)
				}
				fd, err := os.OpenFile(path, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = fd.Close() })
				return fd
			}
			entered, unblock := openFIFO("entered"), openFIFO("unblock")
			release := sync.OnceFunc(func() { _, _ = unblock.WriteString("continue\n") })
			t.Cleanup(release)
			const script = "#!/bin/sh\nprintf 'entered\\n' > entered\nIFS= read -r go < unblock\n"
			if err := os.WriteFile(filepath.Join(root, "gate.sh"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			f := newFramedWorkerStore(t, 2)
			gates := map[string]gate.Gate{"script_runner": &scriptRunnerGate{}}
			f.registry.Register("gates", "evaluate", gatesEvaluateHandler(gates))
			f.registry.Register("workflows", "transition", workflowsTransitionHandler(gates))
			s := startFramedTestSession(t, f.registry, nil)
			t.Cleanup(release)
			finished := seedFramedProcessRecords(t, f, s)
			x := finished["launch-0"].Binding
			opaque := base64.RawURLEncoding.EncodeToString(make([]byte, 32))
			identity := coreplugin.LeaseRootContext{
				Version: 1, Reference: opaque, HostIncarnation: opaque, Audience: "fixture",
				LeaseRootCorrelation: coreplugin.LeaseRootCorrelation{ExecutionID: x.ExecutionID, TaskID: x.TaskID, RunID: x.Run.RunID},
			}
			params := map[string]any{"lease_root_context": identity, "evidence_json": `{"script_path":"gate.sh"}`}
			method := "evaluate"
			if surface == "gates" {
				params["gate_name"] = "script_runner"
			} else {
				method = "transition"
				params["workflow_yaml"] = `
process: {name: script-ordering, version: "1.0"}
states:
  - {name: pending}
  - {name: done, terminal: true, terminal_kind: success}
initial: pending
transitions:
  - {from: pending, to: [done]}
universal_transitions: []
gate_bindings:
  - transition: {from: pending, to: done}
    gate: script_runner
    auto: true
preconditions: []
gates:
  script_runner: {}
params: {claim_timeout: 30m, max_attempts: 1}
`
				params["from"], params["to"] = "pending", "done"
			}
			started := make(chan string, 1)
			go func() {
				line, _ := bufio.NewReader(entered).ReadString('\n')
				started <- line
			}()
			s.send(framedRequest(surface, method, "script", params))
			select {
			case line := <-started:
				if line != "entered\n" {
					t.Fatalf("script entry signal = %q", line)
				}
			case line := <-s.lines:
				t.Fatalf("script returned before entering the barrier: %s", line)
			case <-time.After(framedTestLimit):
				t.Fatal("script never entered the barrier")
			}
			for _, id := range []string{"launch-0", "launch-1"} {
				request := framedRequest("daemon", daemonproto.MethodWorkerProcessRecord, id, finished[id])
				request.Deadline = timefmt.Format(time.Now().Add(2 * time.Second))
				s.send(request)
			}
			seen := make(map[string]bool)
			for range 2 {
				reply := s.response()
				want, ok := finished[reply.RequestID]
				receipt, err := daemonproto.DecodeWorkerProcessRecordResult(reply.Result)
				if !ok || seen[reply.RequestID] || reply.Error != nil || err != nil || receipt.Nonce != want.Record.Nonce || receipt.Phase != "finished" {
					t.Fatalf("process record while script was held: %+v, decoded %v", reply, err)
				}
				seen[reply.RequestID] = true
			}
			release()
			reply := s.response()
			var result struct{ Passed bool }
			err := json.Unmarshal(reply.Result, &result)
			if reply.RequestID != "script" || reply.Error != nil || err != nil || !result.Passed {
				t.Fatalf("script reply: %+v, decoded %v", reply, err)
			}
		})
	}
}
