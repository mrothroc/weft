//go:build darwin

package procidentity

import (
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

func TestDarwinProcessHostUsesMachineAndBootSessionUUID(t *testing.T) {
	const boot = "12345678-1234-4321-8123-123456789abc"
	read := func(machine, session string) processHostSources {
		return darwinProcessHostSources(hostSource(machine), func(key string) (string, error) {
			if key != "kern.bootsessionuuid" {
				t.Fatalf("unexpected sysctl %q", key)
			}
			return session, nil
		})
	}
	first, err := processHostIdentityFromSources(t.Context(), read("machine-a", boot))
	if err != nil {
		t.Fatal(err)
	}
	if first.DerivationVersion != public.ProcessHostDerivationDarwinBootSessionUUID ||
		first.BootID != processHostDigest("process-host-boot-v2", first.ScopeID, boot) {
		t.Fatal("Darwin boot derivation was not bound to the canonical session UUID")
	}
	same, err := processHostIdentityFromSources(t.Context(), read("machine-a", strings.ToUpper(boot)))
	if err != nil || first != same {
		t.Fatal("UUID case changed Darwin process host identity", err)
	}
	second, err := processHostIdentityFromSources(t.Context(), read("machine-a", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"))
	if err != nil || first.ScopeID != second.ScopeID || first.BootID == second.BootID {
		t.Fatal("Darwin boot session UUID was not fenced", err)
	}
	other, err := processHostIdentityFromSources(t.Context(), read("machine-b", boot))
	if err != nil || first.ScopeID == other.ScopeID || first.BootID == other.BootID {
		t.Fatal("Darwin machine identity was not bound", err)
	}
	cause := errors.New("native boot session unavailable")
	bad := darwinProcessHostSources(hostSource("machine-a"), func(string) (string, error) { return "", cause })
	if _, err := processHostIdentityFromSources(t.Context(), bad); !errors.Is(err, cause) {
		t.Fatal("boot session failure was masked", err)
	}
	if _, err := processHostIdentityFromSources(t.Context(), read("", boot)); err == nil {
		t.Fatal("missing machine identity accepted")
	}
	for _, invalid := range []string{"", "00000000-0000-0000-0000-000000000000", "not-a-uuid", "12345678123443218123123456789abc"} {
		if _, err := processHostIdentityFromSources(t.Context(), read("machine-a", invalid)); err == nil {
			t.Errorf("invalid boot session UUID accepted: %q", invalid)
		}
	}
}

func TestDarwinNativeProcessHostIdentity(t *testing.T) {
	session, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		t.Fatal(err)
	}
	first, err := ProcessHostIdentity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second, err := ProcessHostIdentity(t.Context())
	if err != nil || first != second || first.ScopeID == "" {
		t.Fatal("native identity unavailable or unstable", err)
	}
	want := processHostDigest("process-host-boot-v2", first.ScopeID, strings.ToLower(strings.TrimSpace(session)))
	if first.BootID != want {
		t.Fatal("native boot identity does not match kern.bootsessionuuid")
	}
}

func TestDarwinProcessHostStableAcrossClockStep(t *testing.T) {
	boot := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	var keys []string
	sources := darwinProcessHostSources(hostSource("machine-a"), func(key string) (string, error) {
		keys = append(keys, key)
		switch key {
		case "kern.bootsessionuuid":
			return "12345678-1234-4321-8123-123456789abc", nil
		case "kern.boottime":
			return timefmt.Format(boot), nil
		default:
			return "", errors.New("unexpected boot source")
		}
	})
	first, err := processHostIdentityFromSources(t.Context(), sources)
	if err != nil {
		t.Fatal(err)
	}
	boot = boot.Add(57 * time.Millisecond)
	second, err := processHostIdentityFromSources(t.Context(), sources)
	if err != nil {
		t.Fatal(err)
	}
	if first.ScopeID != second.ScopeID || first.BootID != second.BootID {
		t.Fatalf("clock step changed process host identity: first=%+v second=%+v", first, second)
	}
	if len(keys) != 2 || keys[0] != "kern.bootsessionuuid" || keys[1] != keys[0] ||
		first.DerivationVersion != public.ProcessHostDerivationDarwinBootSessionUUID || first != second {
		t.Fatal("captures did not select the boot session UUID derivation")
	}
}

// The native darwin capture remembers the ioreg machine identity, so a later
// capture never execs ioreg inside its budget.
func TestDarwinNativeProcessHostCachesMachineIdentity(t *testing.T) {
	if _, err := ProcessHostIdentity(t.Context()); err != nil {
		t.Fatal(err)
	}
	darwinMachineIdentity.mu.Lock()
	cached := darwinMachineIdentity.value
	darwinMachineIdentity.mu.Unlock()
	if cached == "" {
		t.Fatal("native darwin capture did not remember the machine identity")
	}
}
