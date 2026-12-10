package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCanonicalOwnershipAcrossPackages(t *testing.T) {
	for _, destination := range []string{"internal/daemon/daemonproto", "core/plugin/daemonproto", "other"} {
		t.Run(destination, func(t *testing.T) {
			files := map[string]string{"internal/daemon/daemonproto/methods.go": `package daemonproto;const (A="scheduler_lease";B="scheduler_ack")`, "core/plugin/daemonproto/methods.go": `package daemonproto;const (C="dispatch_lifecycle_open";D="artifact_hook_contract")`}
			root := writeTree(t, files)
			if got, err := scanOwnedTree(root); err != nil || len(got) != 0 {
				t.Fatalf("baseline: %v %v", got, err)
			}
			mutation := `package daemonproto;const (X="dispatch_lifecycle_open";Y="artifact_hook_contract")`
			if destination == "core/plugin/daemonproto" {
				mutation = `package daemonproto;const (X="scheduler_lease";Y="scheduler_ack")`
			}
			writeSource(t, filepath.Join(root, destination, "duplicate.go"), mutation)
			got, err := scanOwnedTree(root)
			if err != nil || len(got) == 0 {
				t.Fatalf("duplicate mutation escaped: %v %v", got, err)
			}
			t.Logf("duplicate refused: %+v", got)
		})
	}
}

func TestOwnedVocabularyRequiresBothInputs(t *testing.T) {
	root := writeTree(t, map[string]string{"internal/daemon/daemonproto/methods.go": canonicalFixture})
	if _, err := scanOwnedTree(root); err == nil {
		t.Fatal("missing public declaration site accepted")
	}
}

func writeSource(t *testing.T, path, source string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
}
