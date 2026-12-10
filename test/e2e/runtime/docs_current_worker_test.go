package runtime

import (
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestDocsCurrentWorkerWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name               string
		current, workStage bool
	}{
		{"auto_pass", true, false}, {"auto_stale", false, false}, {"work_stage_pass", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e2eutil.AssertDocsCurrentWorkerWorkspace(t, e2eutil.HeadBinary(t, "docs current worker"), e2eutil.DocsWorkerCase{Current: tc.current, WorkStage: tc.workStage})
		})
	}
}
