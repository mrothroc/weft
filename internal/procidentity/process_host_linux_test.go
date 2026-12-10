//go:build linux

package procidentity

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"syscall"
	"testing"

	"wefthq.dev/weft/core/execproc"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

func TestLinuxProcessHostBootIDAndCensusNamespace(t *testing.T) {
	boot := "11111111-1111-4111-8111-111111111111"
	readFile := func(path string) ([]byte, error) {
		switch path {
		case "/proc/sys/kernel/random/boot_id":
			return []byte(boot + "\n"), nil
		default:
			return nil, errors.New("unexpected identity source")
		}
	}
	readLink := func(path string) (string, error) {
		if path != "/proc/self/ns/pid" && path != "/proc/1/ns/pid" {
			return "", errors.New("unexpected census namespace source")
		}
		return "pid:[1234]", nil
	}
	first, err := processHostIdentityFromSources(t.Context(), linuxProcessHostSources(linuxTestMachineSource, readFile, readLink, 42))
	if err != nil {
		t.Fatal(err)
	}
	const legacy = `{"scope_id":"f9f02b3317dd7296c811fab3ad4ad795fb10c4ac2a3e994d6a2ae5d669a5f4cb","boot_id":"6780782bfc5347c47ef81c29d7d84e50948e891a0c7aeb676ba329814389ee0a"}`
	raw, err := json.Marshal(first)
	if err != nil || string(raw) != legacy {
		t.Fatalf("Linux process host changed its historical identity: %s, %v", raw, err)
	}
	boot = "22222222-2222-4222-8222-222222222222"
	second, err := processHostIdentityFromSources(t.Context(), linuxProcessHostSources(linuxTestMachineSource, readFile, readLink, 42))
	if err != nil || first.ScopeID != second.ScopeID || first.BootID == second.BootID {
		t.Fatal("boot_id did not fence the kernel lifetime")
	}
	wrongView := func(path string) (string, error) {
		if path == "/proc/1/ns/pid" {
			return "pid:[4321]", nil
		}
		return readLink(path)
	}
	if _, err := processHostIdentityFromSources(t.Context(), linuxProcessHostSources(linuxTestMachineSource, readFile, wrongView, 42)); err == nil {
		t.Fatal("mixed proc and self namespace accepted")
	}
	boot = ""
	if _, err := processHostIdentityFromSources(t.Context(), linuxProcessHostSources(linuxTestMachineSource, readFile, readLink, 42)); err == nil {
		t.Fatal("empty boot_id accepted")
	}
	cause := errors.New("boot_id unreadable")
	badRead := func(path string) ([]byte, error) {
		if path == "/proc/sys/kernel/random/boot_id" {
			return nil, cause
		}
		return readFile(path)
	}
	if _, err := processHostIdentityFromSources(t.Context(), linuxProcessHostSources(linuxTestMachineSource, badRead, readLink, 42)); !errors.Is(err, cause) {
		t.Fatal("unreadable boot_id was masked", err)
	}
}

const (
	linuxHostTestMountinfo = "23 27 0:21 / /proc rw,nosuid,nodev,noexec,relatime shared:13 - proc proc rw\n"
	linuxHostTestStatus    = "Name:\tprocidentity\nTgid:\t42\nNStgid:\t42\n"
)

func linuxHostTestSources(t *testing.T, view, initView, mounts, status string, faults map[string]error) processHostSources {
	t.Helper()
	readFile := func(path string) ([]byte, error) {
		if err := faults[path]; err != nil {
			return nil, err
		}
		switch path {
		case "/proc/sys/kernel/random/boot_id":
			return []byte("11111111-1111-4111-8111-111111111111\n"), nil
		case "/proc/self/mountinfo":
			if mounts != "" {
				return []byte(mounts), nil
			}
		case "/proc/self/status":
			if status != "" {
				return []byte(status), nil
			}
		}
		t.Fatalf("unexpected identity source read: %s", path)
		return nil, nil
	}
	readLink := func(path string) (string, error) {
		if err := faults[path]; err != nil {
			return "", err
		}
		switch path {
		case "/proc/self/ns/pid":
			return view, nil
		case "/proc/1/ns/pid":
			return initView, nil
		default:
			t.Fatalf("unexpected namespace link read: %s", path)
			return "", nil
		}
	}
	machine := func(ctx context.Context) (string, error) {
		if err := faults["/etc/machine-id"]; err != nil {
			return "", err
		}
		return linuxTestMachineSource(ctx)
	}
	return linuxProcessHostSources(machine, readFile, readLink, 42)
}

func linuxTestMachineSource(context.Context) (string, error) {
	return "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", nil
}

func TestLinuxProcessHostIdentityGolden(t *testing.T) {
	// Derived from the pre-change v1 SHA-256 domains and length framing.
	want := public.ProcessHostIdentity{
		ScopeID: "f9f02b3317dd7296c811fab3ad4ad795fb10c4ac2a3e994d6a2ae5d669a5f4cb",
		BootID:  "6780782bfc5347c47ef81c29d7d84e50948e891a0c7aeb676ba329814389ee0a",
	}
	for _, tc := range []struct {
		name string
		deny error
	}{
		{"readable", nil},
		{"EACCES", syscall.EACCES},
		{"EPERM", syscall.EPERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mounts, status string
			faults := make(map[string]error)
			if tc.deny != nil {
				faults["/proc/1/ns/pid"] = &os.PathError{Op: "readlink", Path: "/proc/1/ns/pid", Err: tc.deny}
				mounts = linuxHostTestMountinfo + "24 23 0:22 / /proc/kcore rw - tmpfs tmpfs rw\n"
				status = linuxHostTestStatus
			}
			for _, view := range []string{"pid:[1234]", "pid:[4321]"} {
				sources := linuxHostTestSources(t, view, view, mounts, status, faults)
				got, err := processHostIdentityFromSources(t.Context(), sources)
				if err != nil {
					t.Fatal(err)
				}
				if view == "pid:[1234]" && got != want {
					t.Fatalf("identity differs from baseline: got %+v, want %+v", got, want)
				}
				if view == "pid:[4321]" && (got.ScopeID == want.ScopeID || got.BootID == want.BootID) {
					t.Fatalf("different PID namespace did not fence both digests: %+v", got)
				}
			}
		})
	}
}

func TestLinuxProcessHostIdentityRefusesSourceFailures(t *testing.T) {
	for _, tc := range []struct {
		name, view, initView, path string
		cause                      error
	}{
		{name: "readable mismatch", view: "pid:[1234]", initView: "pid:[4321]"},
		{name: "malformed namespace link", view: "pid:1234", initView: "pid:1234"},
		{name: "malformed self with init denied", view: "pid:1234", path: "/proc/1/ns/pid", cause: syscall.EACCES},
		{name: "zero namespace inode", view: "pid:[0]", initView: "pid:[0]"},
		{name: "self denied", path: "/proc/self/ns/pid", cause: syscall.EACCES},
		{name: "init missing", path: "/proc/1/ns/pid", cause: syscall.ENOENT},
		{name: "init I/O failure", path: "/proc/1/ns/pid", cause: syscall.EIO},
		{name: "machine unavailable", path: "/etc/machine-id", cause: syscall.EIO},
		{name: "boot unavailable", path: "/proc/sys/kernel/random/boot_id", cause: syscall.EACCES},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sources := linuxHostTestSources(t, tc.view, tc.initView, "", "", map[string]error{tc.path: tc.cause})
			got, err := processHostIdentityFromSources(t.Context(), sources)
			if got != (public.ProcessHostIdentity{}) || err == nil || (tc.cause != nil && !errors.Is(err, tc.cause)) {
				t.Fatalf("expected source refusal, got %+v and %v", got, err)
			}
		})
	}
}

func TestLinuxProcessHostFallbackRefusesUnprovenView(t *testing.T) {
	for _, tc := range []struct {
		name, status, mounts, path string
	}{
		{name: "missing NStgid", status: "Tgid: 42\n"},
		{name: "missing Tgid", status: "NStgid: 42\n"},
		{name: "empty NStgid", status: "Tgid: 42\nNStgid:\n"},
		{name: "zero NStgid", status: "Tgid: 42\nNStgid: 0\n"},
		{name: "non-decimal NStgid", status: "Tgid: 42\nNStgid: 0x2a\n"},
		{name: "duplicate NStgid", status: linuxHostTestStatus + "NStgid: 42\n"},
		{name: "duplicate Tgid", status: linuxHostTestStatus + "Tgid: 42\n"},
		{name: "Tgid disagreement", status: "Tgid: 41\nNStgid: 42\n"},
		{name: "NStgid disagreement", status: "Tgid: 42\nNStgid: 41\n"},
		{name: "mixed namespace", status: "Tgid: 41\nNStgid: 41 42\n"},
		{name: "coincident PIDs", status: "Tgid: 42\nNStgid: 42 42\n"},
		{name: "status unreadable", path: "/proc/self/status"},
		{name: "mountinfo unreadable", path: "/proc/self/mountinfo"},
		{name: "malformed mount", mounts: "malformed\n"},
		{name: "partial proc", mounts: strings.Replace(linuxHostTestMountinfo, "/ /proc", "/42 /proc", 1)},
		{name: "stacked proc", mounts: linuxHostTestMountinfo + "24 23 0:22 / /proc rw - proc proc rw\n"},
		{name: "restrictive proc", mounts: strings.TrimSpace(linuxHostTestMountinfo) + ",hidepid=2\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mounts, status := tc.mounts, tc.status
			if mounts == "" {
				mounts = linuxHostTestMountinfo
			}
			if status == "" {
				status = linuxHostTestStatus
			}
			faults := map[string]error{"/proc/1/ns/pid": syscall.EACCES, tc.path: syscall.EIO}
			sources := linuxHostTestSources(t, "pid:[1234]", "", mounts, status, faults)
			got, err := processHostIdentityFromSources(t.Context(), sources)
			if got != (public.ProcessHostIdentity{}) || !errors.Is(err, syscall.EACCES) || (tc.path != "" && !errors.Is(err, syscall.EIO)) {
				t.Fatalf("expected namespace proof refusal, got %+v and %v", got, err)
			}
		})
	}
	for _, path := range []string{
		"/proc/self", "/proc/self/status", "/proc/self/ns/pid", "/proc/self/mountinfo", "/proc/1", "/proc/42/ns", "/proc/42/ns/pid",
		"/proc/42/stat", "/proc/42/status", "/proc/42/cmdline", "/proc/42/exe", "/proc/42/mountinfo", "/proc/stat",
		"/proc/sys", "/proc/sys/kernel", "/proc/sys/kernel/random", "/proc/sys/kernel/random/boot_id",
	} {
		t.Run(path, func(t *testing.T) {
			mounts := linuxHostTestMountinfo + "24 23 0:22 / " + path + " rw - tmpfs tmpfs rw\n"
			faults := map[string]error{"/proc/1/ns/pid": syscall.EACCES}
			sources := linuxHostTestSources(t, "pid:[1234]", "", mounts, "", faults)
			got, err := processHostIdentityFromSources(t.Context(), sources)
			if got != (public.ProcessHostIdentity{}) || !errors.Is(err, syscall.EACCES) {
				t.Fatalf("accepted overmounted evidence path: %+v and %v", got, err)
			}
		})
	}
}

func TestLinuxProcessHostNative(t *testing.T) {
	first, err := ProcessHostIdentity(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	second, err := ProcessHostIdentity(t.Context())
	if err != nil || first != second || first.ScopeID == "" || first.BootID == "" {
		t.Fatalf("native process host identity unavailable or unstable: %+v, %+v, %v", first, second, err)
	}
}

func TestLinuxProcessHostFallbackKeepsUnattributableDrainUnknown(t *testing.T) {
	faults := map[string]error{"/proc/1/ns/pid": syscall.EACCES}
	sources := linuxHostTestSources(t, "pid:[1234]", "", linuxHostTestMountinfo, linuxHostTestStatus, faults)
	if host, err := processHostIdentityFromSources(t.Context(), sources); err != nil || host.ScopeID == "" || host.BootID == "" {
		t.Fatalf("valid fallback identity refused: %+v and %v", host, err)
	}
	cmd, ready, _ := captureCommand(t, false)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := ready.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("live process fixture did not become ready: %q, %v", line, err)
	}
	pid := cmd.Process.Pid
	ctx := t.Context()
	snapshot, sampleErr := linuxRawSnapshot(ctx, []int{pid}, nil, func(int) ([]string, error) {
		return nil, syscall.EACCES
	}, linuxBootTimeSeconds, censusExistence)
	var readErr *ReadError
	if snapshot != nil || !errors.Is(sampleErr, ErrProcessUnverifiable) || !errors.Is(sampleErr, syscall.EACCES) ||
		!errors.As(sampleErr, &readErr) || readErr.PID != pid {
		t.Fatalf("live unreadable row did not refuse census: snapshot=%+v, error=%v", snapshot, sampleErr)
	}
	if err := censusExistence(pid); err != nil {
		t.Fatalf("expected PID %d to remain live: %v", pid, err)
	}
	// The joined leader is a disjoint fixture. Recovery samples without an
	// inherited census scope and decides attribution from the returned rows.
	leader := execproc.ProcessIdentity{PID: 1<<31 - 1, Group: 1<<31 - 1, Birth: "joined leader birth", Nonce: "launch"}
	evidence := execproc.ProcessEvidence{Nonce: leader.Nonce, Leader: leader, Owned: []execproc.ProcessIdentity{leader}, Joined: true}
	initial := execproc.ProcessFinishFacts{Uncertainty: "none"}
	unknown, facts, err := execproc.RecoverProcessEvidence(evidence, initial, nil, sampleErr)
	if err == nil || unknown.DrainKnown || facts.Uncertainty != "sticky" || len(unknown.Owned) != 1 || unknown.Owned[0] != leader {
		t.Fatalf("unreadable row supplied drain evidence: %+v, %+v, %v", unknown, facts, err)
	}
	cleanSnapshot, err := linuxRawSnapshot(ctx, []int{pid}, nil, linuxStatFields, linuxBootTimeSeconds, censusExistence)
	if err != nil {
		t.Fatalf("readable control census failed: %v", err)
	}
	rows, err := cleanSnapshot.project(ctx, timefmt.Format)
	if err != nil || len(rows) != 1 || rows[0].PID != pid || rows[0].Zombie || rows[0].Birth == "" {
		t.Fatalf("readable control lost the live row: %+v, %v", rows, err)
	}
	if drained, _, err := execproc.RecoverProcessEvidence(evidence, initial, rows, nil); err != nil || !drained.DrainKnown {
		t.Fatalf("readable disjoint row obstructed drain: %+v, %v", drained, err)
	}
	if later, _, err := execproc.RecoverProcessEvidence(unknown, facts, rows, nil); err == nil || later.DrainKnown || len(later.Owned) != 1 || later.Owned[0] != leader {
		t.Fatalf("later census cleared sticky uncertainty: %+v, %v", later, err)
	}
}
