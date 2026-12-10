package poolstore

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

const enrollmentKeyCanary = "fleet-test-PRIVATE-KEY-canary-761cc48d613c"

func enrollmentInput(t *testing.T, root string) EnrollRequest {
	t.Helper()
	files := projectRoot(t)
	req := EnrollRequest{
		ProjectRoot: root, EnrollmentID: "enrollment-1", WorkerID: "worker-1",
		Host: "worker.example", Port: 2222, Login: "dev",
		HostKeyFingerprints: []string{"SHA256:IaMOfehQjvmwFs0EGPoJ/bKokCblRh6AXW7ggY8ip2M"},
		PinFile:             filepath.Join(files, "known_hosts"), PinDigest: fmt.Sprintf("%x", sha256.Sum256([]byte("public pins"))),
		IdentityFile: filepath.Join(files, "identity"), IdentityFingerprint: "SHA256:RyAhyQoiMCyqNG5wFv8jYjyl0YhWJoECi3xZSlta1Fk",
		LauncherProfile: "pilot", ExpectedBuild: "weft-fixture", ExpectedContract: "1",
		Capacity: 2, Engines: []string{"claude", "codex"}, NativeScopeID: strings.Repeat("a", 64),
		UpdatedBy: "operator",
	}
	for path, data := range map[string]string{req.PinFile: "public pins", req.IdentityFile: enrollmentKeyCanary} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return req
}

func TestEnrollmentRoundTrip(t *testing.T) {
	root := projectRoot(t)
	clock := func() time.Time { return testTime }
	s := openPool(t, root, clock)
	req := enrollmentInput(t, root)
	want := Enrollment{
		EnrollRequest: req, Revision: 1, State: "active",
		CreatedAt: timefmt.Format(testTime), UpdatedAt: timefmt.Format(testTime),
	}
	got, err := s.Enroll(t.Context(), req)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Enroll = %+v, %v, want %+v", got, err, want)
	}
	reopened := openPool(t, root, clock)
	got, err = reopened.Get(t.Context(), root, req.WorkerID)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Get by worker ID = %+v, %v, want %+v", got, err, want)
	}
	list, err := reopened.List(t.Context(), root)
	if err != nil || !reflect.DeepEqual(list, []Enrollment{want}) {
		t.Errorf("List = %+v, %v, want one committed enrollment", list, err)
	}
	other := projectRoot(t)
	list, err = reopened.List(t.Context(), other)
	if err != nil || len(list) != 0 {
		t.Errorf("List for another project = %+v, %v, want empty", list, err)
	}
	if _, err := reopened.Get(t.Context(), other, req.WorkerID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get for another project = %v, want ErrNotFound", err)
	}
}

func TestEnrollmentDuplicateWorker(t *testing.T) {
	root := projectRoot(t)
	first := openPool(t, root, nil)
	second := openPool(t, root, nil)
	req := enrollmentInput(t, root)
	want, err := first.Enroll(t.Context(), req)
	if err != nil {
		t.Fatalf("seed enrollment: %v", err)
	}
	req.EnrollmentID = "different-enrollment-id"
	req.Host = "replacement.example"
	if _, err := second.Enroll(t.Context(), req); !errors.Is(err, ErrConflict) {
		t.Errorf("duplicate worker with a different enrollment ID = %v, want ErrConflict", err)
	}
	list, err := second.List(t.Context(), root)
	if err != nil || !reflect.DeepEqual(list, []Enrollment{want}) {
		t.Errorf("List after duplicate = %+v, %v, want original enrollment only", list, err)
	}
}

func TestEnrollmentTypedValidation(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, nil)
	req := enrollmentInput(t, root)
	req.Port = 65536
	if _, err := s.Enroll(t.Context(), req); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Enroll with invalid port = %v, want ErrInvalid", err)
	}
	if _, err := s.Get(t.Context(), root, req.WorkerID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Get after invalid enrollment = %v, want ErrNotFound", err)
	}
}

func TestEnrollmentStoresReferencesWithoutKeyBytes(t *testing.T) {
	root := projectRoot(t)
	s := openPool(t, root, nil)
	req := enrollmentInput(t, root)
	if _, err := s.Enroll(t.Context(), req); err != nil {
		t.Fatalf("Enroll with private key file reference: %v", err)
	}
	got, err := s.Get(t.Context(), root, req.WorkerID)
	if err != nil || got.IdentityFile != req.IdentityFile || got.IdentityFingerprint != req.IdentityFingerprint {
		t.Fatalf("Get did not retain key file reference and fingerprint: %v", err)
	}
	path := filepath.Join(root, ".weft", "daemon.db")
	for _, suffix := range []string{"", "-wal", "-journal"} {
		raw, err := os.ReadFile(path + suffix)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(enrollmentKeyCanary)) {
			t.Errorf("private key canary persisted in %s", path+suffix)
		}
	}
}
