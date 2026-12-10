package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type metaResultTransport struct {
	Transport
	result json.RawMessage
}

func (t metaResultTransport) Send(_ context.Context, req *Request) (*Response, error) {
	return &Response{Type: TypeResponse, RequestID: req.RequestID, Result: t.result}, nil
}

func TestMetaResultContract(t *testing.T) {
	const pluginName = "test-plugin"
	const expectedShape = "a JSON-encoded string"
	for _, method := range []string{"skill", "workflow"} {
		t.Run(method, func(t *testing.T) {
			for _, tc := range []struct {
				name, result, content string
				refused               bool
			}{
				{name: "bare_string", result: ` "name: test-content\n" `, content: "name: test-content\n"},
				{name: "empty_string", result: `""`},
				{name: "content_object", result: `{"content":"legacy"}`, refused: true},
				{name: "number", result: `42`, refused: true},
				{name: "array", result: `["content"]`, refused: true},
				{name: "object_without_string_content", result: `{"content":42}`, refused: true},
				{name: "null", result: `null`, refused: true},
				{name: "invalid_json", result: `"unterminated`, refused: true},
				{name: "missing_result", refused: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var logs bytes.Buffer
					var loggedError *ProtocolError
					previous := slog.Default()
					slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{
						Level: slog.LevelDebug,
						ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
							if attr.Key == "error" {
								loggedError, _ = attr.Value.Any().(*ProtocolError)
							}
							return attr
						},
					})))
					t.Cleanup(func() { slog.SetDefault(previous) })

					ctx := context.Background()
					transport := metaResultTransport{result: json.RawMessage(tc.result)}
					if method == "skill" {
						content, err := QueryMetaSkill(ctx, transport, pluginName)
						if content != tc.content {
							t.Errorf("skill content = %q, want %q", content, tc.content)
						}
						if tc.refused {
							assertMetaResultError(t, err, pluginName, method, expectedShape)
						} else if err != nil {
							t.Errorf("skill request failed: %v", err)
						}
					} else {
						root := t.TempDir()
						ExtractMetaWorkflow(ctx, transport, pluginName, root)
						path := filepath.Join(root, ".weft", "workflows", pluginName+".yaml")
						if tc.content != "" {
							data, err := os.ReadFile(path)
							if err != nil || string(data) != tc.content {
								t.Errorf("workflow content = %q, error = %v, want %q", data, err, tc.content)
							}
						} else if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
							t.Errorf("expected no workflow file, stat error = %v", err)
						}
					}

					log := logs.String()
					if tc.refused {
						assertMetaResultError(t, loggedError, pluginName, method, expectedShape)
						if strings.Count(log, "\n") != 1 || !strings.Contains(log, "level=WARN") {
							t.Errorf("expected one warning, got %q", log)
						}
					} else if tc.content == "" {
						if strings.Count(log, "\n") != 1 ||
							!strings.Contains(log, "level=DEBUG") ||
							!strings.Contains(log, "plugin="+pluginName) ||
							!strings.Contains(log, "method=meta/"+method) {
							t.Errorf("expected one debug message naming the plugin and method, got %q", log)
						}
					}
				})
			}
		})
	}
}

func assertMetaResultError(t *testing.T, err error, pluginName, method, expectedShape string) {
	t.Helper()
	var protocol *ProtocolError
	if !errors.As(err, &protocol) || protocol == nil {
		t.Errorf("expected *ProtocolError, got %v", err)
		return
	}
	if protocol.Code != "INVALID_RESULT" ||
		protocol.Details["error_kind"] != "invalid_meta_result" ||
		protocol.Details["plugin"] != pluginName ||
		protocol.Details["method"] != "meta/"+method ||
		protocol.Details["expected_shape"] != expectedShape {
		t.Errorf("unexpected diagnostic: %+v, details = %v", protocol, protocol.Details)
	}
	for _, want := range []string{pluginName, "meta/" + method, expectedShape} {
		if !strings.Contains(protocol.Message, want) {
			t.Errorf("diagnostic message %q does not contain %q", protocol.Message, want)
		}
	}
}

func TestQueryMetaSkill_Error(t *testing.T) {
	transport := NewEmbeddedTransport()
	// No handler registered — should fail.

	_, err := QueryMetaSkill(context.Background(), transport, "test-plugin")
	if err == nil {
		t.Fatal("expected error for missing handler")
	}
}

func TestExtractMetaWorkflow_SkipsExisting(t *testing.T) {
	tmpDir := t.TempDir()

	// Pre-create the workflow file.
	workflowDir := filepath.Join(tmpDir, ".weft", "workflows")
	if err := os.MkdirAll(workflowDir, 0755); err != nil {
		t.Fatal(err)
	}
	workflowPath := filepath.Join(workflowDir, "test-plugin.yaml")
	if err := os.WriteFile(workflowPath, []byte("custom: true\n"), 0644); err != nil {
		t.Fatal(err)
	}

	transport := NewEmbeddedTransport()
	_ = transport.RegisterHandler("meta", "workflow", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		return json.Marshal("should-not-be-written")
	})

	ExtractMetaWorkflow(context.Background(), transport, "test-plugin", tmpDir)

	// Verify the original content is preserved.
	data, err := os.ReadFile(workflowPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "custom: true\n" {
		t.Errorf("existing workflow was overwritten: %q", string(data))
	}
}
