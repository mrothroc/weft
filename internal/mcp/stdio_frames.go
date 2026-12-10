package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"wefthq.dev/weft/core/plugin/transport"
)

const mcpMaxFrameBytes = transport.DefaultMaxFrameBytes

func listenMCPStdio(ctx context.Context, stdio *server.StdioServer, stdin io.Reader, stdout io.Writer, limit int) error {
	// The SDK's notification goroutine observes the context even after Listen
	// returns on EOF or a transport error.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	output := &mcpStdioOutput{writer: stdout}
	input := newMCPStdin(ctx, stdin, output, limit)
	result := make(chan error, 1)
	go func() { result <- stdio.Listen(ctx, input, output) }()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// mcpStdin supplies one bounded line at a time on demand. The SDK reads a
// request only after it completes the preceding one, so a size refusal cannot
// overtake that request's response. There is no input pump to shut down.
type mcpStdin struct {
	ctx     context.Context
	frames  *transport.Reader
	output  *json.Encoder
	pending []byte
}

func newMCPStdin(ctx context.Context, stdin io.Reader, stdout io.Writer, limit int) *mcpStdin {
	return &mcpStdin{
		ctx:    ctx,
		frames: transport.NewReader(stdin, transport.WithBuffer(limit), transport.WithRequiredTerminator()),
		output: json.NewEncoder(stdout),
	}
}

func (r *mcpStdin) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(r.pending) == 0 {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		frame, err := r.frames.ReadFrame()
		if err == nil {
			r.pending = append(frame, '\n')
			break
		}
		var oversized *transport.FrameSizeError
		if !errors.As(err, &oversized) {
			return 0, err
		}
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		// Only the plugin envelope's routing fields can be recovered by the
		// shared reader. A JSON-RPC id in a prefix could be superseded later.
		response := gomcp.NewJSONRPCError(gomcp.NewRequestId(nil), gomcp.INVALID_REQUEST,
			fmt.Sprintf("MCP request exceeds the %d-byte frame limit", oversized.Limit),
			map[string]any{"code": oversized.ErrorCode(), "limit": oversized.Limit, "observed": oversized.Observed})
		if err := r.output.Encode(response); err != nil {
			return 0, fmt.Errorf("write MCP frame size error: %w", err)
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if len(r.pending) == 0 {
		r.pending = nil
	}
	return n, nil
}

// Both mcp-go's fmt.Fprintf and the adapter's json.Encoder write a complete
// line in one call. SDK notifications can write concurrently with either.
type mcpStdioOutput struct {
	mu     sync.Mutex
	writer io.Writer
}

func (w *mcpStdioOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writer.Write(p)
}
