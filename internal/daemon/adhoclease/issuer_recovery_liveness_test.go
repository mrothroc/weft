//go:build darwin || linux

package adhoclease

import (
	"errors"
	"os"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

func TestBindingRecoveryRefusesLiveDispatcher(t *testing.T) {
	self, err := procidentity.Probe(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	// Native PID/birth is real. Bind the census fixture to a fixed scope
	// because unprivileged hosts cannot always obtain its native identity.
	host := daemonproto.ProcessHostIdentity{ScopeID: strings.Repeat("a", 64), BootID: strings.Repeat("b", 64)}
	identity := dispatcherIdentity{Binding: "fixture", PID: os.Getpid(), Birth: timefmt.Format(self.StartedAt.UTC()), UID: os.Geteuid(), Host: host}
	table := procidentity.IndependentTable{Host: host, OperatorUID: int64(os.Geteuid())}
	if err := admitDispatcherAbsence(identity, table); err != nil {
		t.Fatalf("complete absence control refused: %v", err)
	}
	table.Processes = []procidentity.NativeProcess{{Process: execproc.ProcessIdentity{PID: os.Getpid(), Birth: identity.Birth}, UID: int64(os.Geteuid())}}
	if err := admitDispatcherAbsence(identity, table); !errors.Is(err, ErrBindingOwnerLive) {
		t.Fatalf("live owner was not refused: %v", err)
	}
	table.Processes[0].ReadError = errors.New("identity observation unavailable")
	if err := admitDispatcherAbsence(identity, table); !errors.Is(err, ErrBindingOwnerUnproven) {
		t.Fatalf("unreadable owner was not retained: %v", err)
	}
	t.Log("admission refused both the live dispatcher and the unreadable owner")
}
