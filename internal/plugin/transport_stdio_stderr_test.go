package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/transport"
)

func TestStdioStderrPluginChild(t *testing.T) {
	if os.Args[len(os.Args)-1] != "stderr-child" {
		return
	}
	line, err := wire.NewReader(os.Stdin).ReadFrame()
	var req Request
	if err != nil || json.Unmarshal(line, &req) != nil {
		os.Exit(2)
	}
	prefix := strings.Repeat("x", 64<<10)
	switch req.Method {
	case "truncate":
		_, err = fmt.Fprint(os.Stderr, prefix+"dropped-suffix\r\nlater diagnostic\nfinal diagnostic")
	case "flood":
		// The first line exceeds the old scanner cap. The subsequent
		// output fills a pipe unless the parent keeps reading stderr.
		if _, err = fmt.Fprintln(os.Stderr, strings.Repeat("x", 2<<20)); err != nil {
			os.Exit(2)
		}
		_, err = fmt.Fprint(os.Stderr, strings.Repeat(strings.Repeat("y", 4095)+"\n", 256))
	default:
		os.Exit(2)
	}
	if err != nil || wire.NewWriter(os.Stdout).WriteFrame(Response{
		Type: TypeResponse, RequestID: req.RequestID, Result: json.RawMessage(`"ok"`),
	}) != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func TestStdioStderrTruncatesAndDrains(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"truncate", "flood"} {
		t.Run(method, func(t *testing.T) {
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
			t.Cleanup(func() { slog.SetDefault(prev) })
			tr := NewStdioTransportNamed(self, "stderr-fixture", "-test.run=^TestStdioStderrPluginChild$", "--", "stderr-child")
			if err := tr.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tr.Close() }()
			tr.StartReadLoop()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			resp, err := tr.Send(ctx, &Request{Type: TypeRequest, Component: "tools", Method: method})
			if err != nil {
				t.Fatalf("request after plugin stderr writes: %v", err)
			}
			if string(resp.Result) != `"ok"` {
				t.Fatalf("result = %s, want ok", resp.Result)
			}
			select {
			case <-tr.waitDone:
			case <-ctx.Done():
				t.Fatal("plugin did not exit after stderr drained")
			}
			if method == "truncate" {
				const marker = "[weft: stderr line truncated: 14 bytes dropped]"
				if output := logs.String(); !strings.Contains(output, strings.Repeat("x", 64<<10)+" "+marker) ||
					strings.Contains(output, "dropped-suffix") {
					t.Error("stderr log did not retain exactly the first 64 KiB plus the 14-byte truncation marker")
				}
				if !strings.HasSuffix(string(tr.Stderr()), "later diagnostic\nfinal diagnostic\n") {
					t.Error("stderr capture lost the lines after truncation")
				}
			}
		})
	}
}
