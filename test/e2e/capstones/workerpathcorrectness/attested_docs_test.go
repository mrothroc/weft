//go:build unix

package workerpathcorrectness

import (
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// The outside-allowlist allocation can pass only through the live host verifier.
// Replacement keeps the pathname and seeds callable docs, but changes the inode;
// the gate must refuse it before either lease/project generator executes.
func docsCurrentAttestedSandbox(t *testing.T) {
	var fixture *e2eutil.DocsWorkerFixture
	parent := t
	for _, tc := range []struct {
		name    string
		options e2eutil.DocsWorkerCase
	}{
		{"current", e2eutil.DocsWorkerCase{Current: true}},
		{"stale", e2eutil.DocsWorkerCase{}},
		{"replacement_root", e2eutil.DocsWorkerCase{Current: true, ReplaceRoot: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.options.ReplaceRoot {
				// The revision run has a retained lease. Start this independent probe in a fresh fixture.
				e2eutil.NewDocsWorkerFixture(t, e2eutil.PublicationBinary()).AssertWorkspace(t, tc.options, false)
				return
			}
			if fixture == nil {
				fixture = e2eutil.NewDocsWorkerFixture(parent, e2eutil.PublicationBinary())
			}
			fixture.AssertWorkspace(t, tc.options, true)
		})
	}
}
