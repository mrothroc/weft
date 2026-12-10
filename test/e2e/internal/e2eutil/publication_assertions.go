//go:build unix

package e2eutil

import (
	"strings"
	"testing"
)

func AssertPublicationPrompt(t *testing.T, f *PublicationFixture) {
	t.Helper()
	if !strings.Contains(f.Observed("input"), "Keep this run local. Do not push, create remote references, or publish through external services.") {
		t.Fatal("actual adapter input omitted local-only directive")
	}
}

func AssertPublicationResult(t *testing.T, f *PublicationFixture) {
	t.Helper()
	if !strings.Contains(f.Git("show", f.Observed("head")+":answer.go"), "return 42") {
		t.Fatal("retained commit does not contain the accepted work")
	}
	f.Git("merge-base", "--is-ancestor", f.Observed("base"), f.Observed("head"))
}
