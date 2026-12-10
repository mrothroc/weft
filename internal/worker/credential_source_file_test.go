package worker

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestFileCredentialSourceRoundTripCreates0600File(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	source := FileCredentialSource{WorkerID: "worker-file-round-trip"}
	want := fileTestCredential("worker-file-round-trip")

	if err := source.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	path := filepath.Join(home, ".weft", "workers", "worker-file-round-trip.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat credential file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("credential file permissions = %v, want 0600", got)
	}

	got, err := source.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Load() = %#v, want %#v", got, want)
	}
}

func TestFileCredentialSourceSaveUsesCredentialWorkerID(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	source := FileCredentialSource{}
	want := fileTestCredential("worker-file-from-credential")

	if err := source.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}

	path := filepath.Join(home, ".weft", "workers", "worker-file-from-credential.json")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("Stat credential file: %v", err)
	}
}

func TestFileCredentialSourceDeleteRemovesFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	source := FileCredentialSource{WorkerID: "worker-file-delete"}
	if err := source.Save(fileTestCredential("worker-file-delete")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := source.Delete(); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	path := filepath.Join(home, ".weft", "workers", "worker-file-delete.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("Stat after Delete error = %v, want not exist", err)
	}
	_, err := source.Load()
	if err == nil {
		t.Fatal("Load after Delete succeeded, want error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("Load after Delete error = %v, want not found", err)
	}
}

func TestNewKeychainCredentialSourceReturnsFileSourceWhenDisabled(t *testing.T) {
	t.Setenv(WorkerKeychainEnv, "off")

	source := NewKeychainCredentialSource("worker-file-selected", nil)
	if _, ok := source.(FileCredentialSource); !ok {
		t.Fatalf("NewKeychainCredentialSource() = %T, want FileCredentialSource", source)
	}
}

func fileTestCredential(workerID string) Credential {
	return Credential{
		AccessToken:       atOne,
		AccessTokenExpiry: time.Date(2026, 5, 1, 12, 30, 0, 0, time.UTC),
		RefreshToken:      rtOne,
		WorkerID:          workerID,
		Attributes:        map[string]string{"tenant_id": "tenant-file"},
	}
}
