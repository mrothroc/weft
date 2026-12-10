package transport

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	ProtocolVersion         = "1.0"
	DefaultHandshakeTimeout = 10 * time.Second
	DefaultShutdownTimeout  = 5 * time.Second
	// DefaultTerminateGracePeriod is the cleanup window after SIGTERM before a hard kill.
	DefaultTerminateGracePeriod = 500 * time.Millisecond
)

// CapHostPersistent declares that the host process is long-lived relative to
// any single command: it survives after responding to a request, keeps the
// plugin process alive, and can service later requests against the plugin's
// in-process state (for example, polling a background session started by an
// earlier request). One-shot CLI invocations MUST NOT declare this capability.
// Absence is the fail-closed, one-shot default.
const CapHostPersistent = "host.persistent"

// CapDelegatedGateCredentialV1 offers the optional private gate request field.
const CapDelegatedGateCredentialV1 = "protocol.delegated_gate_credential_v1"

// ErrIncompatibleMajorVersion indicates the host and plugin advertise
// protocol versions with differing major components and cannot interoperate.
var ErrIncompatibleMajorVersion = errors.New("transport: incompatible protocol major version")

// DefaultHostCapabilities returns a fresh host capability map.
//
// The tokens advertise protocol-level framing capabilities, NOT component
// names. Component IDs (gates, storage, …) are plugin-owned opaque strings
// and are NOT enumerated here.
//
// Backward-compatibility note: the previous values ("gates", "resources",
// "storage") were component-name strings. They are no longer advertised by
// the host. Plugin binaries that checked for those keys on the host's
// capability map should treat their absence as equivalent to the old
// "present + true" value — the framing protocol is unchanged. Capability-map
// keys do not participate in version negotiation, so existing plugin binaries
// that share the host's protocol major version continue to handshake
// correctly.
func DefaultHostCapabilities() map[string]bool {
	return map[string]bool{
		"protocol.request":           true,
		"protocol.heartbeat":         true,
		"protocol.shutdown":          true,
		CapDelegatedGateCredentialV1: true,
	}
}

// Outcome reports the result of protocol-version negotiation.
type Outcome struct {
	Compatible bool
	Warning    string
	Err        error // non-nil only when Compatible is false
}

// Negotiate compares host and plugin protocol versions.
//
// Negotiation is permissive across minor and patch drift, but fails fast when
// the advertised major protocol components are incompatible.
func Negotiate(hostVersion, pluginVersion string) Outcome {
	if hostVersion == pluginVersion {
		return Outcome{Compatible: true}
	}
	hostMajor, ok := majorVersion(hostVersion)
	if !ok {
		return Outcome{Compatible: false, Err: ErrIncompatibleMajorVersion}
	}
	pluginMajor, ok := majorVersion(pluginVersion)
	if !ok {
		return Outcome{Compatible: false, Err: ErrIncompatibleMajorVersion}
	}
	if hostMajor != pluginMajor {
		return Outcome{Compatible: false, Err: ErrIncompatibleMajorVersion}
	}
	return Outcome{
		Compatible: true,
		Warning:    fmt.Sprintf("protocol version mismatch: host=%q plugin=%q", hostVersion, pluginVersion),
	}
}

// majorVersion extracts the leading numeric component of a dotted version
// string (the substring before the first '.', or the whole string when no '.'
// is present). It returns ok=false when that component is empty or contains a
// non-digit, so an unparseable version fails closed during negotiation.
//
// Negotiation only compares major components for equality, so the token is
// validated as a run of digits rather than parsed into an integer; this avoids
// imposing a width limit on the leading component.
func majorVersion(v string) (string, bool) {
	major := v
	if i := strings.IndexByte(v, '.'); i >= 0 {
		major = v[:i]
	}
	if major == "" {
		return "", false
	}
	for _, r := range major {
		if r < '0' || r > '9' {
			return "", false
		}
	}
	return major, true
}
