package transport

import (
	"errors"
	"testing"
	"time"
)

func TestNegotiateExactMatch(t *testing.T) {
	got := Negotiate("1.0", "1.0")
	if !got.Compatible {
		t.Fatal("Compatible = false, want true")
	}
	if got.Warning != "" {
		t.Fatalf("Warning = %q, want empty", got.Warning)
	}
}

func TestNegotiateCompatibilityPolicy(t *testing.T) {
	tests := []struct {
		name           string
		hostVersion    string
		pluginVersion  string
		wantCompatible bool
		wantWarning    bool
		wantErr        bool
	}{
		{"exact", "1.0", "1.0", true, false, false},
		{"minor differs", "1.0", "1.1", true, true, false},
		{"minor differs higher major", "2.3", "2.7", true, true, false},
		{"major differs", "1.0", "2.0", false, false, true},
		{"major differs large", "1.0", "9.9", false, false, true},
		{"both empty", "", "", true, false, false},
		{"unparseable plugin major", "1.0", "x.y", false, false, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Negotiate(tt.hostVersion, tt.pluginVersion)
			if got.Compatible != tt.wantCompatible {
				t.Fatalf("Compatible = %v, want %v", got.Compatible, tt.wantCompatible)
			}
			if tt.wantErr {
				if got.Compatible {
					t.Fatal("Compatible = true, want false")
				}
				if got.Warning != "" {
					t.Fatalf("Warning = %q, want empty", got.Warning)
				}
				if !errors.Is(got.Err, ErrIncompatibleMajorVersion) {
					t.Fatalf("Err = %v, want ErrIncompatibleMajorVersion", got.Err)
				}
				return
			}
			if tt.wantWarning {
				if !got.Compatible {
					t.Fatal("Compatible = false, want true")
				}
				if got.Warning == "" {
					t.Fatal("Warning = empty, want non-empty")
				}
				if got.Err != nil {
					t.Fatalf("Err = %v, want nil", got.Err)
				}
				return
			}
			if !got.Compatible {
				t.Fatal("Compatible = false, want true")
			}
			if got.Warning != "" {
				t.Fatalf("Warning = %q, want empty", got.Warning)
			}
			if got.Err != nil {
				t.Fatalf("Err = %v, want nil", got.Err)
			}
		})
	}
}

func TestNegotiateBothEmpty(t *testing.T) {
	got := Negotiate("", "")
	if !got.Compatible {
		t.Fatal("Compatible = false, want true")
	}
	if got.Warning != "" {
		t.Fatalf("Warning = %q, want empty", got.Warning)
	}
}

func TestDefaultHostCapabilities_FreshCopy(t *testing.T) {
	first := DefaultHostCapabilities()
	second := DefaultHostCapabilities()
	// Mutating one copy must not affect another.
	first["protocol.request"] = false

	if !second["protocol.request"] || !second["protocol.heartbeat"] || !second["protocol.shutdown"] {
		t.Fatalf("second capabilities = %#v, want all defaults true", second)
	}
	if first["protocol.heartbeat"] != true || first["protocol.shutdown"] != true {
		t.Fatalf("first capabilities = %#v, want unchanged entries true", first)
	}
}

func TestDefaultHostCapabilities_ProtocolTokens(t *testing.T) {
	caps := DefaultHostCapabilities()
	// Must advertise protocol-feature tokens, not component names.
	for _, want := range []string{"protocol.request", "protocol.heartbeat", "protocol.shutdown"} {
		if !caps[want] {
			t.Errorf("DefaultHostCapabilities()[%q] = false, want true", want)
		}
	}
	// Must NOT advertise component names (those are plugin-owned opaque strings).
	for _, legacy := range []string{"gates", "resources", "storage"} {
		if caps[legacy] {
			t.Errorf("DefaultHostCapabilities()[%q] = true; component names must not be advertised by the host", legacy)
		}
	}
}

func TestHandshakeTimeoutBoundary(t *testing.T) {
	if DefaultHandshakeTimeout != 10*time.Second {
		t.Fatalf("DefaultHandshakeTimeout = %s, want %s", DefaultHandshakeTimeout, 10*time.Second)
	}
	if DefaultShutdownTimeout != 5*time.Second {
		t.Fatalf("DefaultShutdownTimeout = %s, want %s", DefaultShutdownTimeout, 5*time.Second)
	}
	if DefaultTerminateGracePeriod != 500*time.Millisecond {
		t.Fatalf("DefaultTerminateGracePeriod = %s, want %s", DefaultTerminateGracePeriod, 500*time.Millisecond)
	}
}

func TestDefaultHostCapabilities_NotPersistent(t *testing.T) {
	if CapHostPersistent != "host.persistent" {
		t.Fatalf("CapHostPersistent = %q, want host.persistent", CapHostPersistent)
	}
	if _, present := DefaultHostCapabilities()[CapHostPersistent]; present {
		t.Fatal("default capabilities advertise a persistent host")
	}
}
