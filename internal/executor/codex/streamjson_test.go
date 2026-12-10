package codex

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
)

const (
	testThread        = "{\"type\":\"thread.started\",\"thread_id\":\"native\"}\n"
	testFinal         = "{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"answer\"}}\n{\"type\":\"turn.completed\"}\n"
	testCommandPrefix = `{"type":"item.completed","item":{"id":"item_0","type":"command_execution","command":"go test -v ./...","aggregated_output":"`
	testCommandSuffix = `","exit_code":0,"status":"completed"}}` + "\n"
)

func writeNative(t *testing.T, c *sessionCollector, data []byte) {
	t.Helper()
	if n, err := c.Write(data); n != len(data) || err != nil {
		t.Fatalf("Write = %d, %v, want %d, nil", n, err, len(data))
	}
}

func TestCodexStreamJSONOversizedCommand(t *testing.T) {
	command := testCommandPrefix + strings.Repeat("x", 1<<20) + testCommandSuffix
	if got := len(command) - 1; got != 1048738 {
		t.Fatalf("fixture has %d record bytes", got)
	}
	for _, tc := range []struct {
		name   string
		chunks []string
		count  uint64
	}{
		{"one_write", []string{testThread + command + testFinal}, 1},
		{"split_suffix", []string{testThread, command[:4096], command[4096 : len(command)-1], "\n" + testFinal}, 1},
		{"two_records", []string{testThread, command[:1<<20], command[1<<20:] + command + testFinal}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var capture, tee bytes.Buffer
			c := newSessionCollector("model", "")
			c.transform(&capture, &tee)
			for _, chunk := range tc.chunks {
				writeNative(t, c, []byte(chunk))
			}
			_ = c.Close()
			id, err := c.observation()
			if err != nil || id != "native" || capture.String() != "answer" || tee.String() != "answer" || c.omittedCommands != tc.count {
				t.Fatalf("id=%q error=%v capture=%q tee=%q omitted=%d want %d", id, err, capture.String(), tee.String(), c.omittedCommands, tc.count)
			}
		})
	}
}

func TestCodexStreamJSONOversizedCommandBounded(t *testing.T) {
	c := newSessionCollector("model", "")
	c.transform(io.Discard, io.Discard)
	writeNative(t, c, []byte(testThread+testCommandPrefix))
	chunk := bytes.Repeat([]byte("x"), 32<<10)
	for i := 0; i < (64<<20)/len(chunk); i++ {
		writeNative(t, c, chunk)
		if len(c.pending) > 1<<20 || cap(c.pending) > 1<<20 {
			t.Fatalf("write %d retained %d bytes with capacity %d", i, len(c.pending), cap(c.pending))
		}
	}
	for _, fragment := range []string{"\\", "\"\\u0", "04", "1\xc3", "\xa9", testCommandSuffix + testFinal} {
		writeNative(t, c, []byte(fragment))
	}
	_ = c.Close()
	if id, err := c.observation(); id != "native" || err != nil || c.omittedCommands != 1 {
		t.Fatalf("id=%q error=%v omitted=%d", id, err, c.omittedCommands)
	}
}

func TestCodexStreamJSONOversizeBoundaries(t *testing.T) {
	payload := strings.Repeat("x", 1<<20)
	command := testCommandPrefix + payload + testCommandSuffix
	late := strings.Repeat(" ", 16<<10)
	for _, tc := range []struct{ name, record, reason string }{
		{"thread", `{"type":"thread.started","thread_id":"` + payload + "\"}\n", "NATIVE_OUTPUT_TOO_LARGE"},
		{"agent", `{"type":"item.completed","item":{"type":"agent_message","text":"` + payload + "\"}}\n", "NATIVE_OUTPUT_TOO_LARGE"},
		{"completed", `{"type":"turn.completed","extra":"` + payload + "\"}\n", "NATIVE_OUTPUT_TOO_LARGE"},
		{"failed", `{"type":"turn.failed","error":{"message":"` + payload + "\"}}\n", "NATIVE_OUTPUT_TOO_LARGE"},
		{"error", `{"type":"error","message":"` + payload + "\"}\n", "NATIVE_OUTPUT_TOO_LARGE"},
		{"unknown", strings.Replace(command, "item.completed", "item.unknown", 1), "NATIVE_OUTPUT_TOO_LARGE"},
		{"late_event_type", "{" + late + command[1:], "NATIVE_OUTPUT_TOO_LARGE"},
		{"late_item_type", strings.Replace(command, `"type":"command_execution"`, late+`"type":"command_execution"`, 1), "NATIVE_OUTPUT_TOO_LARGE"},
		{"untyped", payload + "x", "NATIVE_OUTPUT_TOO_LARGE"},
		{"oversized_suffix", command[:len(command)-2] + `,"extra":"` + payload + "\"}\n", "NATIVE_OUTPUT_TOO_LARGE"},
		{"malformed", "{\"type\":}\n", "NATIVE_OUTPUT_INVALID"},
		{"partial", strings.TrimSuffix(testThread, "\n"), "NATIVE_OUTPUT_INVALID"},
		{"partial_oversize", strings.TrimSuffix(command, "\n"), "NATIVE_OUTPUT_INVALID"},
		{"bad_suffix", command[:len(command)-2] + "]\n", "NATIVE_OUTPUT_INVALID"},
		{"bad_escape", testCommandPrefix + payload + "\\q" + testCommandSuffix, "NATIVE_OUTPUT_INVALID"},
		{"bad_utf8", testCommandPrefix + payload + "\xff" + testCommandSuffix, "NATIVE_OUTPUT_INVALID"},
		{"duplicate_type", command[:len(command)-2] + ",\"TYPE\":\"turn.failed\"}\n", "NATIVE_OUTPUT_INVALID"},
		{"duplicate_item", command[:len(command)-2] + ",\"\\u0069tem\":{\"type\":\"agent_message\"}}\n", "NATIVE_OUTPUT_INVALID"},
		{"foreign_model", command[:len(command)-2] + ",\"model\":\"foreign\"}\n", "NATIVE_MODEL_MISMATCH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newSessionCollector("model", "")
			c.transform(io.Discard, io.Discard)
			writeNative(t, c, []byte(tc.record))
			primary := c.Close()
			var failure *coreexecutor.ExecutionFailureError
			if !errors.As(primary, &failure) || failure.Reason != tc.reason || !failure.InspectionRequired {
				t.Errorf("error = %v, want %s with inspection", primary, tc.reason)
			}
			if id, err := c.observation(); id != "" || err == nil || err != primary || c.completed {
				t.Errorf("failed record produced completion or lost its error: id=%q error=%v complete=%t", id, err, c.completed)
			}
			if c.omittedCommands != 0 && tc.name != "foreign_model" {
				t.Errorf("refused record counted as an omission: %d", c.omittedCommands)
			}
		})
	}
	t.Run("exact_limit", func(t *testing.T) {
		record := testCommandPrefix + strings.Repeat("x", (1<<20)-len(testCommandPrefix)-len(testCommandSuffix)+1) + testCommandSuffix
		c := newSessionCollector("model", "")
		writeNative(t, c, []byte(testThread+record+testFinal))
		_ = c.Close()
		if id, err := c.observation(); id != "native" || err != nil || c.omittedCommands != 0 {
			t.Fatalf("id=%q error=%v omitted=%d", id, err, c.omittedCommands)
		}
	})
}

func TestCodexStreamJSONBoundsAndPartial(t *testing.T) {
	for _, data := range []string{strings.Repeat("x", maxSessionLine+1), `{"type":"thread.started","thread_id":"partial"}`} {
		var capture bytes.Buffer
		collector := newSessionCollector("model", "")
		writer := collector.transform(&capture, io.Discard)
		if _, err := writer.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if closer, ok := writer.(io.Closer); ok {
			_ = closer.Close()
		}
		if _, err := collector.observation(); err == nil {
			t.Fatal("oversized or unterminated control accepted")
		}
	}
}
func TestCodexStreamJSONChunkedUnknownTelemetry(t *testing.T) {
	var capture bytes.Buffer
	collector := newSessionCollector("model", "")
	writer := collector.transform(&capture, io.Discard)
	data := "{\"type\":\"telemetry\",\"count\":1}\n{\"type\":\"thread.started\",\"thread_id\":\"native\"}\n{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"answer\"}}\n{\"type\":\"turn.completed\"}\n"
	for _, b := range []byte(data) {
		if _, err := writer.Write([]byte{b}); err != nil {
			t.Fatal(err)
		}
	}
	if closer, ok := writer.(io.Closer); ok {
		if err := closer.Close(); err != nil {
			t.Fatal(err)
		}
	}
	id, err := collector.observation()
	if err != nil || id != "native" || capture.String() != "answer" {
		t.Fatal(id, capture.String(), err)
	}
}

func TestCodexStreamJSONRejectsUntypedRecord(t *testing.T) {
	for _, line := range []string{"null", "{}"} {
		c := newSessionCollector("model", "")
		var output bytes.Buffer
		writer := c.transform(&output, io.Discard)
		data := line + "\n{\"type\":\"thread.started\",\"thread_id\":\"native\"}\n{\"type\":\"turn.completed\"}\n"
		if _, err := writer.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if closer, ok := writer.(io.Closer); ok {
			_ = closer.Close()
		}
		if _, err := c.observation(); err == nil {
			t.Fatal("untyped record accepted", line)
		}
	}
}

func TestCodexCollectorClosePreservesPrimaryError(t *testing.T) {
	for _, first := range []string{
		`{"type":"telemetry","model":"foreign"}` + "\n",
		"invalid JSON\n",
		strings.Repeat("x", maxSessionLine+1),
	} {
		collector := newSessionCollector("model", "")
		writer := collector.transform(io.Discard, io.Discard)
		if _, err := writer.Write([]byte(first)); err != nil {
			t.Fatal(err)
		}
		primary := collector.err
		if primary == nil {
			t.Fatal("fixture did not produce a primary error")
		}
		if _, err := writer.Write([]byte(strings.Repeat("x", maxSessionLine+1))); err != nil {
			t.Fatal(err)
		}
		if err := collector.Close(); err != primary {
			t.Errorf("primary error %v replaced by %v", primary, err)
		}
		if _, err := collector.observation(); err != primary {
			t.Errorf("observation lost primary error: %v", err)
		}
	}
}
