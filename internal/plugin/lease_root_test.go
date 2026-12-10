package plugin

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
)

type rootTestAuthority struct {
	mu       sync.Mutex
	deadline time.Time
	done     chan struct{}
	revoked  bool
}

func (a *rootTestAuthority) LeaseRootValidity() (time.Duration, <-chan struct{}, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revoked {
		return 0, a.done, coreplugin.ErrLeaseRootRevoked
	}
	remaining := time.Until(a.deadline)
	if remaining <= 0 {
		return 0, a.done, coreplugin.ErrLeaseRootExpired
	}
	return remaining, a.done, nil
}
func (a *rootTestAuthority) revoke() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.revoked {
		a.revoked = true
		close(a.done)
	}
}

func rootTestRegistration(t *testing.T) (*LeaseRootRegistry, coreplugin.LeaseRootBootstrap, coreplugin.LeaseRootContext, string, *rootTestAuthority, func()) {
	t.Helper()
	r, err := NewLeaseRootRegistry()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	b, err := r.Bootstrap("fixture")
	if err != nil {
		t.Fatal(err)
	}
	a := &rootTestAuthority{deadline: time.Now().Add(time.Minute), done: make(chan struct{})}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	value, release, err := r.RegisterLeaseRoot(t.Context(), root, a, coreplugin.LeaseRootCorrelation{RunID: "run", ExecutionID: "execution", TaskID: "task"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	value.Audience = b.Audience
	return r, b, value, root, a, release
}

func TestLeaseRootVerifier(t *testing.T) {
	for _, fault := range []string{"live", "unattested", "parent", "sibling", "descendant", "correlation", "incarnation", "audience", "authentication", "released", "lost", "expired", "host_closed", "replacement"} {
		t.Run(fault, func(t *testing.T) {
			r, b, value, root, a, release := rootTestRegistration(t)
			permit, err := b.Verify(t.Context(), value, root)
			if err != nil {
				t.Fatalf("positive control: %v", err)
			}
			permit.Close()
			switch fault {
			case "unattested":
				value.Reference, _ = coreplugin.LeaseRootRandom()
			case "parent":
				root = filepath.Dir(root)
			case "sibling":
				root = t.TempDir()
			case "descendant":
				root = filepath.Join(root, "child")
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
			case "correlation":
				value.ExecutionID = "other"
			case "incarnation":
				value.HostIncarnation, _ = coreplugin.LeaseRootRandom()
			case "audience":
				value.Audience = "other"
			case "authentication":
				b.Secret, _ = coreplugin.LeaseRootRandom()
			case "released":
				release()
			case "lost":
				a.revoke()
			case "expired":
				a.mu.Lock()
				a.deadline = time.Now().Add(-time.Second)
				a.mu.Unlock()
			case "host_closed":
				r.Close()
			case "replacement":
				if err := os.Rename(root, root+"-original"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(root + "-original") })
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
			}
			permit, err = b.Verify(t.Context(), value, root)
			if fault == "live" {
				if err != nil {
					t.Fatal(err)
				}
				permit.Close()
				return
			}
			if err == nil {
				permit.Close()
				t.Fatal("invalid root acquired a permit")
			}
			if fault == "expired" && err.Error() != "lease_root_expired" {
				t.Fatalf("expiry was not enforced: %v", err)
			}
		})
	}
}

func TestLeaseRootPermitRevocationAndRenewal(t *testing.T) {
	for _, fault := range []string{"loss", "release", "expiry", "host_closed", "renewal"} {
		t.Run(fault, func(t *testing.T) {
			r, b, value, root, a, release := rootTestRegistration(t)
			permit, err := b.Verify(t.Context(), value, root)
			if err != nil {
				t.Fatal(err)
			}
			defer permit.Close()
			switch fault {
			case "loss":
				a.revoke()
			case "release":
				release()
			case "expiry":
				a.mu.Lock()
				a.deadline = time.Now().Add(-time.Second)
				a.mu.Unlock()
			case "host_closed":
				r.Close()
			case "renewal":
				a.mu.Lock()
				a.deadline = time.Now().Add(2 * time.Minute)
				a.mu.Unlock()
				if err := permit.Recheck(t.Context()); err != nil {
					t.Fatal(err)
				}
				return
			}
			select {
			case <-permit.Context().Done():
			case <-time.After(3 * time.Second):
				t.Fatal("permit survived revocation")
			}
			if err := permit.Recheck(t.Context()); err == nil {
				t.Fatal("revoked permit revalidated")
			}
		})
	}
}

func TestLeaseRootContextCannotRegister(t *testing.T) {
	r, _, _, root, _, _ := rootTestRegistration(t)
	ctx := coreplugin.WithLeaseRootRegistrar(context.Background(), r)
	if _, err := coreplugin.ObserveLeaseRoot(ctx, root); err == nil {
		t.Fatal("missing authority registered a root")
	}
	for _, raw := range []string{`null`, `{}`, `{"version":1,"VERSION":1}`, `{"worker_created":true}`} {
		if _, err := coreplugin.DecodeLeaseRootContext([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	secret, _ := coreplugin.LeaseRootRandom()
	query := coreplugin.LeaseRootQuery{Root: root, Nonce: "nonce"}
	encoded, err := coreplugin.EncodeLeaseRootMessage(secret, "request", query)
	if err != nil {
		t.Fatal(err)
	}
	var decoded coreplugin.LeaseRootQuery
	if err := coreplugin.DecodeLeaseRootMessage(encoded, secret, "request", &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded != query {
		t.Fatal("message changed")
	}
	if err := coreplugin.DecodeLeaseRootMessage(encoded, secret, "response", &decoded); err == nil {
		t.Fatal("direction replay accepted")
	}
}

func TestLeaseRootRegistryCloseRemovesControlDirectory(t *testing.T) {
	r, err := NewLeaseRootRegistry()
	if err != nil {
		t.Fatal(err)
	}
	dir := r.dir
	if _, err := os.Stat(filepath.Join(dir, "verify.sock")); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r.Close()
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("normal Close retained control directory: %v", err)
	}
}

func TestLeaseRootBootstrapEnvironment(t *testing.T) {
	for _, key := range coreplugin.LeaseRootEnvKeys {
		t.Setenv(key, "ambient-forged-bootstrap")
	}
	for _, mode := range []PluginEnvMode{EnvModeEnforce, EnvModeObserve} {
		for _, grant := range []bool{false, true} {
			t.Run(mode.String()+map[bool]string{false: "/absent", true: "/injected"}[grant], func(t *testing.T) {
				out := filepath.Join(t.TempDir(), "environment")
				tr := NewStdioTransportWithMode(writeEnvDumpScript(t, out), "root-env", mode)
				defer func() { _ = tr.Close() }()
				if grant {
					for _, key := range coreplugin.LeaseRootEnvKeys {
						tr.SetEnv(key, "host-injected")
					}
				}
				env := readChildEnvKeys(t, tr, out)
				for _, key := range coreplugin.LeaseRootEnvKeys {
					want := ""
					if grant {
						want = "host-injected"
					}
					if env[key] != want {
						t.Fatalf("reserved bootstrap key %s was not host-controlled", key)
					}
				}
			})
		}
	}
}
