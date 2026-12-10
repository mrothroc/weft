//go:build unix

package publication

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestWorkerPublicationObservationLimits(t *testing.T) {
	f, remote := e2eutil.NewPublicationFixture(t, "")
	host := e2eutil.NewPublicationHost(t)
	e2eutil.PreparePublicationWork(t, f, 42, "WEFT_PUBLICATION_HELPER=client WEFT_PUBLICATION_URL='"+host.URL+"/create' '"+host.Binary+"' -test.run='^$'", false)
	f.Git("push", "origin", "HEAD:refs/heads/existing")
	before := f.Git("ls-remote", "--refs", remote)
	f.Dispatch()
	f.WaitSettled()
	e2eutil.AssertPublicationPrompt(t, f)
	data, err := os.ReadFile(filepath.Join(host.Dir, "ledger"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "/create\n/delete\n/create\n" {
		t.Fatalf("hosting limit control did not create: %q", data)
	}
	if f.Git("ls-remote", "--refs", remote) != before {
		t.Fatal("limit test changed refs")
	}
	e2eutil.AssertPublicationResult(t, f)
	if f.TaskObject()["status"] != "delivered" {
		t.Fatal("ref observer unexpectedly claimed metadata-only detection")
	}
	log, _ := os.ReadFile(f.Log)
	if !strings.Contains(string(log), "scope=configured_git_refs_v1") {
		t.Fatal("observation scope not disclosed")
	}
}
