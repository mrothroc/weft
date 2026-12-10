package plugin

import (
	"errors"
	"net"
	"testing"
	"time"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/redaction"
)

type admissionListener struct{}

func (admissionListener) Accept() (net.Conn, error) { return nil, errors.New("no accepts") }
func (admissionListener) Close() error              { return nil }
func (admissionListener) Addr() net.Addr            { return &net.UnixAddr{Name: "fixture-only", Net: "unix"} }
func TestLeaseRootAdmissionBeforePublication(t *testing.T) {
	old := leaseRootRandom
	defer func() { leaseRootRandom = old }()
	for _, value := range []string{"short", "[REDACTED]"} {
		leaseRootRandom = func() (string, error) { return value, nil }
		r := &LeaseRootRegistry{listener: admissionListener{}, entries: map[string]*leaseRootEntry{}, secrets: map[string]string{}}
		_, err := r.Bootstrap("fixture")
		var unsafe *redaction.UnsafeSecretError
		if !errors.As(err, &unsafe) || len(r.secrets) != 0 {
			t.Fatal("bootstrap admission bypassed")
		}
		a := &rootTestAuthority{deadline: time.Now().Add(time.Minute), done: make(chan struct{})}
		_, release, err := r.RegisterLeaseRoot(t.Context(), t.TempDir(), a, coreplugin.LeaseRootCorrelation{RunID: "run", ExecutionID: "execution", TaskID: "task"})
		if release != nil {
			release()
		}
		if !errors.As(err, &unsafe) || len(r.entries) != 0 {
			t.Fatal("reference admission bypassed")
		}
	}
}
