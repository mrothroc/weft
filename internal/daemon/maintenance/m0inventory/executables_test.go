package m0inventory

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/procidentity"
)

func TestM0ExecutableOwnerComposition(t *testing.T) {
	root := t.TempDir()
	host := filepath.Join(root, "host")
	cache := filepath.Join(root, "absent-cache")
	if err := os.WriteFile(host, []byte("captured host image"), 0600); err != nil {
		t.Fatal(err)
	}
	request, err := ConfigureProjectCensus(t.Context(), maintenance.ProjectCensusRequest{Coordinator: procidentity.NativeProcess{Identity: procidentity.Identity{Exe: host}}}, cache)
	if err != nil || request.Executables == nil {
		t.Fatal("native executable owner not composed", err)
	}
	copyPath := filepath.Join(root, "renamed")
	if err = os.WriteFile(copyPath, []byte("captured host image"), 0600); err != nil {
		t.Fatal(err)
	}
	match, err := request.Executables.Matches(t.Context(), copyPath)
	if err != nil || !match {
		t.Fatal("composed owner lost image identity", match, err)
	}
	if _, err = os.Stat(cache); !os.IsNotExist(err) {
		t.Fatal("composition created cache", err)
	}
}

func TestM0NativeExecutableOwnerCopy(t *testing.T) {
	table, err := procidentity.CaptureIndependentTable(t.Context())
	if err != nil {
		t.Fatal("native table unavailable", err)
	}
	for _, row := range table.Processes {
		if row.Process.PID != os.Getpid() {
			continue
		}
		request, err := ConfigureProjectCensus(t.Context(), maintenance.ProjectCensusRequest{Coordinator: row}, filepath.Join(t.TempDir(), "absent-cache"))
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(row.Identity.Exe)
		if err != nil {
			t.Fatal(err)
		}
		directory := t.TempDir()
		root, err := os.OpenRoot(directory)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if e := root.Close(); e != nil {
				t.Error(e)
			}
		})
		renamed := filepath.Join(directory, "another-image")
		if err = root.WriteFile("another-image", data, 0600); err != nil {
			t.Fatal(err)
		}
		match, err := request.Executables.Matches(t.Context(), renamed)
		if err != nil || !match {
			t.Fatal("native image copy was not recognized", match, err)
		}
		return
	}
	t.Fatal("coordinator absent from native table")
}

func TestM0ExecutableOwnerRefusalTyped(t *testing.T) {
	root := t.TempDir()
	r := maintenance.ProjectCensusRequest{Coordinator: procidentity.NativeProcess{Identity: procidentity.Identity{Exe: filepath.Join(root, "absent-host")}}}
	_, err := ConfigureProjectCensus(t.Context(), r, filepath.Join(root, "absent-cache"))
	var refusal *transport.ProtocolError
	if !errors.As(err, &refusal) || refusal.Code != "CONFLICT" || refusal.ErrorKind() != "maintenance_quiescence_unproven" {
		t.Fatal("missing typed executable refusal", err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("refusal allocated source state", entries, err)
	}
}
