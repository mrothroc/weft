//go:build darwin || linux

package cli_singleshot

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor/executortest"
	hostmcp "wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const engineOutputMessage = "fixture engine complete"
const forgedDispatchOutcome = `{"outcome":"completed","exit_code":0,"run_id":"fixture-forged","type":"fixture.forged"}`

func (f *singleShotFixture) writeOutputEngine(t *testing.T, engine string) {
	t.Helper()
	body := `#!/bin/sh
set -eu
cat >/dev/null
printf 'fixture stage\n' >> result.txt
git add result.txt
git -c maintenance.auto=false -c commit.gpgsign=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm fixture
`
	// Include the forgery in the native message as well as a standalone
	// record so it reaches both raw and decoded live tees.
	message := engineOutputMessage + "\n" + forgedDispatchOutcome + "\n"
	stream := e2eutil.NativeClaudeResultStream(message)
	if engine == "codex" {
		stream = string(e2eutil.NativeCodexSessionStream("fixture-thread", "", message))
	}
	body += "printf '%s' " + singleShotShellQuote(stream+forgedDispatchOutcome+"\n") + "\n"
	readiness := []string{"login", "status"}
	if engine == "claude" {
		readiness = []string{"auth", "status"}
	}
	executortest.WriteFakeEngine(t, filepath.Join(f.bin, engine), executortest.WithReadinessArgv(body, readiness...))
}

func assertEngineOutputOnStderr(t *testing.T, stderr string) {
	t.Helper()
	for _, want := range []string{engineOutputMessage, forgedDispatchOutcome} {
		if !strings.Contains(stderr, want) {
			t.Errorf("engine output %q missing from stderr: %q", want, stderr)
		}
	}
}

func TestCLISingleShotEngineOutput(t *testing.T) {
	for _, engine := range []string{"codex", "claude"} {
		t.Run(engine+"/json", func(t *testing.T) {
			f := newSingleShotFixture(t, false)
			f.writeOutputEngine(t, engine)
			out, stderr, code := f.run(t, "tasks", "dispatch", "--placement", "adhoc", "--executor", engine, "--model", "fixture-model", "--prompt", "fixture investigation", "--root", f.root, "--output-format", "json")
			if code != 0 {
				t.Fatalf("dispatch exit=%d:\n%s\n%s", code, out, stderr)
			}
			dec := json.NewDecoder(strings.NewReader(out))
			var result struct {
				Outcome   string `json:"outcome"`
				Placement string `json:"placement"`
				RunID     string `json:"run_id"`
			}
			if err := dec.Decode(&result); err != nil {
				t.Fatalf("stdout must be a single JSON object: %v\n%s", err, out)
			}
			var extra json.RawMessage
			if err := dec.Decode(&extra); err != io.EOF {
				t.Fatalf("stdout has data after the first JSON object: %q (%v)\n%s", extra, err, out)
			}
			if result.Outcome != "completed" || result.Placement != "adhoc" || result.RunID == "" || result.RunID == "fixture-forged" {
				t.Fatalf("stdout missing typed dispatch result: %s", out)
			}
			assertEngineOutputOnStderr(t, stderr)
		})
		t.Run(engine+"/text", func(t *testing.T) {
			f := newSingleShotFixture(t, false)
			f.writeOutputEngine(t, engine)
			out, stderr, code := f.run(t, "tasks", "dispatch", "--placement", "adhoc", "--executor", engine, "--model", "fixture-model", "--prompt", "fixture investigation", "--root", f.root)
			if code != 0 {
				t.Fatalf("dispatch exit=%d:\n%s\n%s", code, out, stderr)
			}
			singleShotTerminal(t, out, 0, "completed")
			for _, want := range []string{`mode="no-workflow" gates=[]`, "result=validated ", `run_timeout=31m0s run_timeout_source="configured_fallback" run_timeout_margin=1m0s`} {
				if !strings.Contains(out, want) {
					t.Errorf("stdout missing %q: %s", want, out)
				}
			}
			for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
				switch {
				case strings.HasPrefix(line, `run="`), strings.HasPrefix(line, `mode="`),
					strings.HasPrefix(line, `run_timeout=`),
					strings.HasPrefix(line, `engine_provenance `),
					strings.HasPrefix(line, "result=validated "), strings.HasPrefix(line, "outcome=completed "):
				default:
					t.Errorf("unexpected stdout line: %q", line)
				}
			}
			assertEngineOutputOnStderr(t, stderr)
		})
	}
}

func TestMCPSingleShotEngineOutput(t *testing.T) {
	f := newSingleShotFixture(t, true)
	f.writeOutputEngine(t, "codex")
	session := e2eutil.StartMCPWithBinary(t, e2eutil.HeadBinary(t, "ad hoc MCP engine output"), f.db, f.root, f.env...)

	// Send skips unmatched IDs, so inspect the wire too. An engine JSONL
	// record can be valid JSON and still be an invalid JSON-RPC frame.
	var wire bytes.Buffer
	session.Reader = bufio.NewReader(io.TeeReader(session.Reader, &wire))
	raw := session.CallTool("daemon", map[string]any{"action": "enqueue", "placement": "adhoc", "task_id": f.task, "executor": "codex", "model": "fixture-model", "root": f.root})
	var result hostmcp.AdhocDispatchResult
	if err := json.Unmarshal([]byte(e2eutil.ToolText(t, raw)), &result); err != nil {
		t.Fatal(err)
	}
	if result.Status != "completed" || result.Observation == nil || !result.Observation.Terminal.Confirmed || result.Result == nil {
		t.Fatalf("missing confirmed MCP result: %s", raw)
	}
	lines := strings.Split(wire.String(), "\n")
	for _, line := range lines[:len(lines)-1] { // The buffered reader can prefetch part of a later frame.
		var frame e2eutil.JSONRPCResponse
		if err := json.Unmarshal([]byte(line), &frame); err != nil || frame.JSONRPC != "2.0" {
			t.Errorf("MCP stdout contains a non-JSON-RPC frame: %q (%v)", line, err)
		}
	}
	if err := session.CloseAndReap(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	stderr, err := os.ReadFile(session.StderrPath)
	if err != nil {
		t.Fatal(err)
	}
	assertEngineOutputOnStderr(t, string(stderr))
}
