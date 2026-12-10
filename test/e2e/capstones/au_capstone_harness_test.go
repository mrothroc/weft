package capstones

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func auPage(t *testing.T, m map[string]any, count, limit, offset int, more bool) []any {
	t.Helper()
	p := e2eutil.MapField(t, m, "pagination")
	e2eutil.AssertFields(t, p, map[string]any{"count": count, "limit": limit, "offset": offset, "has_more": more})
	rows := e2eutil.RowsField(t, m, "items")
	if len(rows) != count {
		t.Fatalf("page row count=%d want=%d", len(rows), count)
	}
	return rows
}

func auMCPObject(t *testing.T, s *e2eutil.MCPSession, tool string, args map[string]any) map[string]any {
	t.Helper()
	return e2eutil.ToolObject(t, s.CallTool(tool, args))
}

func auRawFreshness(t *testing.T, raw json.RawMessage) (map[string]any, bool) {
	t.Helper()
	m := e2eutil.DecodeObject(t, string(raw))
	isError, _ := m["isError"].(bool)
	for _, c := range e2eutil.RowsField(t, m, "content") {
		entry, ok := c.(map[string]any)
		if !ok {
			continue
		}
		text, _ := entry["text"].(string)
		var body map[string]any
		if json.Unmarshal([]byte(text), &body) == nil {
			if v, ok := body["daemon_freshness"].(map[string]any); ok {
				return v, isError
			}
		}
	}
	t.Fatalf("missing daemon_freshness envelope: content count=%d; keys=%v", len(e2eutil.RowsField(t, m, "content")), e2eutil.SortedKeys(m))
	return nil, false
}

func auRowID(t *testing.T, row any) string {
	t.Helper()
	m, ok := row.(map[string]any)
	if !ok {
		t.Fatalf("page row boundary: expected object, got %T", row)
	}
	id, ok := m["id"].(string)
	if !ok || id == "" {
		t.Fatalf("page row boundary: missing/empty id (type %T); keys=%v", m["id"], e2eutil.SortedKeys(m))
	}
	return id
}

func auCopyBinary(t *testing.T, source, destination string) {
	t.Helper()
	input, err := os.Open(source) // #nosec G703 -- read-only operator-selected capstone binary.
	if err != nil {
		t.Fatalf("open binary for copy: %v", err)
	}
	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0700) // #nosec G703 -- fresh destination owned by the fixture's t.TempDir.
	if err != nil {
		t.Fatalf("create binary copy: %v", errors.Join(err, input.Close()))
	}
	_, copyErr := io.Copy(output, input)
	if err := errors.Join(copyErr, output.Close(), input.Close()); err != nil {
		t.Fatalf("stream/close binary copy: %v", err)
	}
}

func auFileSHA256(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path) // #nosec G703 -- read-only selected binary or its fixture-owned copy.
	if err != nil {
		t.Fatalf("open binary for hash: %v", err)
	}
	digest := sha256.New()
	_, copyErr := io.Copy(digest, file)
	if err := errors.Join(copyErr, file.Close()); err != nil {
		t.Fatalf("stream/close binary hash: %v", err)
	}
	return fmt.Sprintf("%x", digest.Sum(nil))
}
