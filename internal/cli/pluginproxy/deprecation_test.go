package pluginproxy

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

type closedNotice struct{}

func (closedNotice) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestEscalationCommandsAliasToDecisions(t *testing.T) {
	schema := actionSchema()
	schema["x-weft-deprecated-actions"] = map[string]any{"echo": "weft decisions answer"}
	bt := testTool(schema, &fakeTransport{resp: &plugin.Response{Result: []byte(`[1,2]`)}})
	for _, view := range []pluginOutputView{outputPassthrough, outputJSON} {
		var notice bytes.Buffer
		for _, w := range []io.Writer{&notice, closedNotice{}} {
			var stdout bytes.Buffer
			if err := dispatchRendered(t.Context(), bt, map[string]any{"action": "echo"}, &stdout, w, view); err != nil || stdout.String() != "[1,2]\n" {
				t.Fatalf("JSON changed %q: %v", stdout.String(), err)
			}
		}
		if strings.Count(notice.String(), "weft decisions answer") != 1 {
			t.Fatalf("missing replacement %q", notice.String())
		}
	}
}
