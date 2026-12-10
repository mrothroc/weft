package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

func TestMCPStdinRejectsOversizedLine(t *testing.T) {
	const limit = 4 << 10
	const payloadBytes = 16 << 20
	const prefix = `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"padding":"`
	const suffix = `"}}`
	const next = "{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"ping\"}\n"
	input := io.MultiReader(strings.NewReader(prefix), io.LimitReader(mcpPaddingReader{}, payloadBytes), strings.NewReader(suffix+"\n"+next))
	var output bytes.Buffer

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	stdin := bufio.NewReader(newMCPStdin(t.Context(), input, &output, limit))
	line, err := stdin.ReadString('\n')
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 16*limit {
		t.Errorf("stdin allocated %d bytes for a %d-byte payload with a %d-byte cap", allocated, payloadBytes, limit)
	} else {
		t.Logf("stdin allocated %d bytes for a %d-byte payload with a %d-byte cap", allocated, payloadBytes, limit)
	}
	if err != nil || line != next {
		t.Errorf("read %d bytes, error %v; want the intact %d-byte next line", len(line), err, len(next))
	}
	assertMCPFrameSizeResponse(t, output.Bytes(), limit, len(prefix)+payloadBytes+len(suffix))
	if _, err := stdin.ReadByte(); err != io.EOF {
		t.Errorf("final read error = %v, want EOF", err)
	}
}

func TestMCPStdioRecoversAfterOversizedRequest(t *testing.T) {
	const limit = 256
	oversized := `{"jsonrpc":"2.0","id":1,"method":"ping","params":{"padding":"` + strings.Repeat("x", limit) + `"}}`
	const initialize = `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}}}`
	input := strings.NewReader(oversized + "\n" + initialize + "\n" + initialize)
	var output bytes.Buffer
	stdio := server.NewStdioServer(server.NewMCPServer("fixture", "test"))
	if err := listenMCPStdio(t.Context(), stdio, input, &output, limit); err != nil {
		t.Fatalf("listen: %v", err)
	}

	scanner := bufio.NewScanner(&output)
	if !scanner.Scan() {
		t.Fatal("missing oversized-request response")
	}
	assertMCPFrameSizeResponse(t, scanner.Bytes(), limit, len(oversized))
	if !scanner.Scan() {
		t.Fatal("missing initialize response")
	}
	var response struct {
		ID     int                    `json:"id"`
		Result gomcp.InitializeResult `json:"result"`
		Error  json.RawMessage        `json:"error"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.ID != 2 || response.Result.ServerInfo.Name != "fixture" || len(response.Error) != 0 {
		t.Errorf("initialize response = %s", scanner.Bytes())
	}
	if scanner.Scan() || scanner.Err() != nil {
		t.Errorf("unexpected output after initialize: %q, %v", scanner.Bytes(), scanner.Err())
	}
}

func assertMCPFrameSizeResponse(t *testing.T, line []byte, limit, observed int) {
	t.Helper()
	var response struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Data    struct {
				Code     string `json:"code"`
				Limit    int    `json:"limit"`
				Observed int    `json:"observed"`
			} `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(line, &response); err != nil {
		t.Errorf("missing FRAME_TOO_LARGE response: %v", err)
		return
	}
	if response.JSONRPC != gomcp.JSONRPC_VERSION || string(response.ID) != "null" ||
		response.Error.Code != gomcp.INVALID_REQUEST || response.Error.Data.Code != "FRAME_TOO_LARGE" ||
		response.Error.Data.Limit != limit || response.Error.Data.Observed != observed ||
		!strings.Contains(response.Error.Message, fmt.Sprint(limit)) {
		t.Errorf("response = %s; want FRAME_TOO_LARGE with null id, limit=%d and observed=%d", line, limit, observed)
	}
}

type mcpPaddingReader struct{}

func (mcpPaddingReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}
