package procidentity

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

func hostSource(value string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return value, nil }
}

func TestProcessHostScopeAndBootBinding(t *testing.T) {
	read := func(machine, boot, view string) public.ProcessHostIdentity {
		t.Helper()
		id, err := processHostIdentityFromSources(t.Context(), processHostSources{machine: hostSource(machine), boot: hostSource(boot), view: hostSource(view)})
		if err != nil {
			t.Fatalf("complete native identity refused: %v", err)
		}
		raw, err := json.Marshal(id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := public.DecodeProcessHostIdentity(raw); err != nil {
			t.Fatal("native identity does not satisfy the wire codec", err)
		}
		if len(id.ScopeID) != 64 || len(id.BootID) != 64 || strings.ToLower(id.ScopeID) != id.ScopeID || strings.ToLower(id.BootID) != id.BootID {
			t.Fatal("identity is not a lowercase digest")
		}
		return id
	}
	first := read("machine-a", "boot-a", "view-a")
	if first != read("machine-a", "boot-a", "view-a") {
		t.Fatal("native identity is unstable")
	}
	rebooted := read("machine-a", "boot-b", "view-a")
	if first.ScopeID != rebooted.ScopeID || first.BootID == rebooted.BootID {
		t.Fatal("boot change did not preserve scope and fence kernel lifetime")
	}
	for _, other := range []public.ProcessHostIdentity{read("machine-b", "boot-a", "view-a"), read("machine-a", "boot-a", "view-b")} {
		if first.ScopeID == other.ScopeID || first.BootID == other.BootID {
			t.Fatal("machine or census view was not bound into both digests")
		}
	}
	if read("ab", "boot-a", "c").ScopeID == read("a", "boot-a", "bc").ScopeID {
		t.Fatal("host framing permits concatenation ambiguity")
	}
}

func TestProcessHostIdentityRefusesMissingSources(t *testing.T) {
	cause := errors.New("native source unavailable")
	for _, key := range []string{"machine", "boot", "view"} {
		for _, failure := range []bool{false, true} {
			sources := processHostSources{machine: hostSource("machine"), boot: hostSource("boot"), view: hostSource("view")}
			read := hostSource("")
			if failure {
				read = func(context.Context) (string, error) { return "", cause }
			}
			switch key {
			case "machine":
				sources.machine = read
			case "boot":
				sources.boot = read
			case "view":
				sources.view = read
			}
			id, err := processHostIdentityFromSources(t.Context(), sources)
			if err == nil || id != (public.ProcessHostIdentity{}) || failure && !errors.Is(err, cause) || execproc.IsCensusSnapshotUnavailable(err) {
				t.Errorf("unavailable %s source yielded authority: id=%+v err=%v", key, id, err)
			}
		}
	}
}

func TestProcessHostIdentityHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	read := func(context.Context) (string, error) {
		t.Fatal("cancelled identity read reached native source")
		return "", nil
	}
	id, err := processHostIdentityFromSources(ctx, processHostSources{machine: read, boot: read, view: read})
	if !errors.Is(err, context.Canceled) || id != (public.ProcessHostIdentity{}) {
		t.Fatal("cancelled identity read returned authority", err)
	}
}
