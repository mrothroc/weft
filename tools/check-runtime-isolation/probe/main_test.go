//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestUsageListsAllCommands(t *testing.T) {
	err := run(t.Context(), nil, strings.NewReader(""), io.Discard)
	if err == nil {
		t.Fatal("missing arguments accepted")
	}
	for _, command := range []string{
		"probe baseline RUNTIME_ROOT",
		"probe verify RUNTIME_ROOT < BASELINE_JSON",
		"probe bundle-reference RUNTIME_ROOT",
		"probe bundle-checksums RUNTIME_ROOT < CHECKSUMS_JSON",
	} {
		if !strings.Contains(err.Error(), command) {
			t.Errorf("usage omits %q: %v", command, err)
		}
	}
}

func TestParentEvidenceFailsClosed(t *testing.T) {
	now := time.Now()
	for _, scenario := range []string{"stable", "different-current-ppid", "dead", "recycled", "parent-exec", "unavailable", "missing", "unstable-ppid", "zombie", "owner-recycled"} {
		t.Run(scenario, func(t *testing.T) {
			parent := &runtimepath.OwnerProcess{PID: 41, Birth: timefmt.Format(now.Add(-time.Hour)), Exe: "/parent"}
			record := runtimepath.OwnerRecord{Version: 2, Owner: runtimepath.OwnerProcess{PID: 42, Birth: timefmt.Format(now), Exe: "/self"}, ParentPID: 41, Parent: parent}
			if scenario == "missing" {
				record.Parent = nil
			}
			topCalls := 0
			ppid, verified := parentEvidence(t.Context(), record, func(pid int) (procidentity.Identity, error) {
				if pid == 42 {
					birth := now
					if scenario == "owner-recycled" {
						birth = birth.Add(time.Millisecond)
					}
					return procidentity.Identity{StartedAt: birth, Exe: "/self"}, nil
				}
				if scenario == "dead" {
					return procidentity.Identity{}, procidentity.ErrProcessGone
				}
				if scenario == "unavailable" {
					return procidentity.Identity{}, procidentity.ErrUnsupported
				}
				birth, exe := now.Add(-time.Hour), "/parent"
				if scenario == "recycled" {
					birth = birth.Add(time.Millisecond)
				}
				if scenario == "parent-exec" {
					exe = "/other"
				}
				return procidentity.Identity{StartedAt: birth, Exe: exe}, nil
			}, func(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
				topCalls++
				row := execproc.ProcessIdentity{PID: pid, ParentPID: 41, Birth: record.Owner.Birth, Zombie: scenario == "zombie"}
				if scenario == "different-current-ppid" || (scenario == "unstable-ppid" && topCalls == 2) {
					row.ParentPID = 99
				}
				return row, nil
			})
			want := scenario == "stable" || scenario == "different-current-ppid"
			if verified != want {
				t.Fatalf("parent verified=%v want %v", verified, want)
			}
			if want && (topCalls != 2 || (scenario == "different-current-ppid" && ppid != 99)) {
				t.Fatalf("lost primitive current topology: ppid=%d calls=%d", ppid, topCalls)
			}
		})
	}
}

func TestLiveOwnerFailsClosed(t *testing.T) {
	now := time.Now()
	record := runtimepath.OwnerRecord{Owner: runtimepath.OwnerProcess{PID: os.Getpid(), Birth: timefmt.Format(now), Exe: "/fixture"}}
	cases := []struct {
		name     string
		identity procidentity.Identity
		err      error
		want     bool
	}{
		{"same", procidentity.Identity{StartedAt: now, Exe: "/fixture"}, nil, true},
		{"reused", procidentity.Identity{StartedAt: now.Add(time.Hour), Exe: "/fixture"}, nil, false},
		{"reused-within-match-tolerance", procidentity.Identity{StartedAt: now.Add(time.Millisecond), Exe: "/fixture"}, nil, false},
		{"wrong-executable", procidentity.Identity{StartedAt: now, Exe: "/other"}, nil, false},
		{"unreadable", procidentity.Identity{}, errors.New("permission denied"), false},
		{"unsupported", procidentity.Identity{}, procidentity.ErrUnsupported, false},
		{"exited", procidentity.Identity{}, procidentity.ErrProcessExited, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := liveOwner(record, func(int) (procidentity.Identity, error) { return tc.identity, tc.err }); got != tc.want {
				t.Fatalf("live=%v want %v", got, tc.want)
			}
		})
	}
}

func TestVerifyRefusesMetadataReplacement(t *testing.T) {
	record := runtimepath.OwnerRecord{Version: 1, ID: strings.Repeat("a", 32), Owner: runtimepath.OwnerProcess{PID: os.Getpid(), Birth: timefmt.Format(time.Now()), Exe: "/fixture"}, Targets: []runtimepath.OwnerTarget{{Kind: runtimepath.OwnerWorkspace, Path: "workspaces/" + strings.Repeat("b", 64) + "/" + strings.Repeat("c", 32), Inode: 1}}}
	before := runtimepath.RegisteredOwner{Record: record, Path: "run-owners/" + record.ID + ".json", File: runtimepath.OwnerFile{Inode: 1}}
	after := before
	after.File.Inode = 2
	if _, err := verify(t.Context(), []runtimepath.RegisteredOwner{before}, []runtimepath.RegisteredOwner{after}, procidentity.Probe); err == nil {
		t.Fatal("accepted replacement")
	}
}

func TestVerifyDoesNotRetainEarlierLiveOwnerEvidence(t *testing.T) {
	live, err := procidentity.Capture(t.Context(), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	record := runtimepath.OwnerRecord{Version: 2, ID: strings.Repeat("a", 32), Owner: runtimepath.OwnerProcess{PID: os.Getpid(), Birth: timefmt.Format(live.StartedAt), Exe: live.Exe}, ParentPID: 41, Parent: &runtimepath.OwnerProcess{PID: 41, Birth: timefmt.Format(live.StartedAt), Exe: "/parent"}, Targets: []runtimepath.OwnerTarget{{Kind: runtimepath.OwnerWorkspace, Path: "workspaces/" + strings.Repeat("b", 64) + "/" + strings.Repeat("c", 32), Inode: 1}}}
	view := runtimepath.RegisteredOwner{Record: record, Path: "run-owners/" + record.ID + ".json"}
	selfReads := 0
	result, err := verify(t.Context(), nil, []runtimepath.RegisteredOwner{view}, func(pid int) (procidentity.Identity, error) {
		if pid == record.Owner.PID {
			selfReads++
			if selfReads > 1 {
				return procidentity.Identity{}, procidentity.ErrProcessGone
			}
			return live, nil
		}
		return procidentity.Identity{StartedAt: live.StartedAt, Exe: "/parent"}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Records[0].Verified {
		t.Fatal("owner observed gone during parent validation retained earlier live verdict")
	}
}

func TestVerifyReportsSortedByRegistrationThenPath(t *testing.T) {
	now := time.Now()
	var views []runtimepath.RegisteredOwner
	for _, entry := range []struct{ id, path string }{{"b", "last"}, {"a", "second"}, {"a", "first"}} {
		record := runtimepath.OwnerRecord{Version: 1, ID: strings.Repeat(entry.id, 32), Owner: runtimepath.OwnerProcess{PID: os.Getpid(), Birth: timefmt.Format(now), Exe: "/fixture"}, Targets: []runtimepath.OwnerTarget{{Kind: runtimepath.OwnerWorkspace, Path: "workspaces/" + strings.Repeat("c", 64) + "/" + strings.Repeat("d", 32), Inode: 1}}}
		views = append(views, runtimepath.RegisteredOwner{Record: record, Path: entry.path})
	}
	for range 64 {
		result, err := verify(t.Context(), nil, views, func(int) (procidentity.Identity, error) {
			return procidentity.Identity{StartedAt: now, Exe: "/fixture"}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Records) != 3 || result.Records[0].Path != "first" || result.Records[1].Path != "second" || result.Records[2].Path != "last" {
			t.Fatalf("nondeterministic report order: %+v", result.Records)
		}
	}
}
