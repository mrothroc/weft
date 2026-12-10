//go:build darwin || linux

package runtimepath

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/procidentity"
)

func ownerTestLayout(t *testing.T) (Layout, string) {
	t.Helper()
	layout, err := Resolve(filepath.Join(t.TempDir(), "runtime"), "")
	if err != nil {
		t.Fatal(err)
	}
	target := "workspaces/" + strings.Repeat("a", 64) + "/" + strings.Repeat("b", 32)
	if err := os.MkdirAll(filepath.Join(layout.Root, filepath.FromSlash(target)), 0700); err != nil {
		t.Fatal(err)
	}
	return layout, target
}

func TestCaptureOwnerParentRaces(t *testing.T) {
	for _, scenario := range []string{"stable", "parent-unavailable", "parent-never-executed", "parent-exiting", "parent-recycled", "ppid-changed", "birth-changed", "owner-recycled", "owner-unavailable", "zombie", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			now := time.Now()
			self := procidentity.Identity{StartedAt: now, Exe: "/self"}
			parent := procidentity.Identity{StartedAt: now.Add(-time.Hour), Exe: "/parent"}
			topCalls := 0
			ports := ownerCapturePorts{
				capture: func(ctx context.Context, pid int) (procidentity.Identity, error) {
					if pid == 42 {
						return self, nil
					}
					if scenario == "parent-never-executed" {
						// The real capture waits for a first exec that a forked
						// shell never performs, spending the caller's whole budget.
						<-ctx.Done()
						return procidentity.Identity{}, errors.Join(procidentity.ErrProcessNotExec, ctx.Err())
					}
					if scenario == "parent-unavailable" {
						return procidentity.Identity{}, procidentity.ErrUnsupported
					}
					if scenario == "parent-exiting" {
						<-ctx.Done()
						return procidentity.Identity{}, errors.Join(procidentity.ErrProcessExiting, ctx.Err())
					}
					return parent, nil
				},
				live: func(pid int) (procidentity.Identity, error) {
					if pid == 42 {
						if scenario == "owner-unavailable" {
							return procidentity.Identity{}, os.ErrPermission
						}
						if scenario == "owner-recycled" {
							return procidentity.Identity{StartedAt: now.Add(time.Millisecond), Exe: self.Exe}, nil
						}
						return self, nil
					}
					if scenario == "parent-recycled" {
						return procidentity.Identity{StartedAt: parent.StartedAt.Add(time.Millisecond), Exe: parent.Exe}, nil
					}
					if scenario == "parent-never-executed" {
						return procidentity.Identity{}, &procidentity.ProcessStateError{PID: pid, Identity: procidentity.Identity{StartedAt: parent.StartedAt}, Kind: procidentity.ErrProcessNotExec}
					}
					if scenario == "parent-exiting" {
						return procidentity.Identity{}, &procidentity.ProcessStateError{PID: pid, Identity: procidentity.Identity{StartedAt: parent.StartedAt}, Kind: procidentity.ErrProcessExiting}
					}
					return parent, nil
				},
				topology: func(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
					topCalls++
					row := execproc.ProcessIdentity{PID: pid, ParentPID: 41, Birth: timefmt.Format(now)}
					if topCalls == 2 && scenario == "ppid-changed" {
						row.ParentPID = 40
					}
					if topCalls == 2 && scenario == "birth-changed" {
						row.Birth = timefmt.Format(now.Add(time.Second))
					}
					row.Zombie = scenario == "zombie"
					return row, nil
				},
				// Keep the exiting-parent wait short: ownerProbeBudget is the
				// operative bound, and the aggregate ownerCaptureBudget is not.
				budget: 20 * time.Millisecond,
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if scenario == "cancelled" {
				cancel()
			}
			start := time.Now()
			owner, ppid, observed, err := captureOwnerEvidence(ctx, 42, ports)
			elapsed := time.Since(start)
			wantError := scenario != "stable" && scenario != "parent-unavailable" && scenario != "parent-never-executed" && scenario != "parent-exiting" && scenario != "parent-recycled"
			if (err != nil) != wantError {
				t.Fatalf("capture error=%v wantError=%v", err, wantError)
			}
			if scenario == "owner-unavailable" && !errors.Is(err, os.ErrPermission) {
				t.Fatalf("lost creator probe cause: %v", err)
			}
			if !wantError {
				if owner.PID != 42 || ppid != 41 || topCalls != 2 {
					t.Fatalf("unbracketed evidence: %+v %d calls=%d", owner, ppid, topCalls)
				}
				if (observed != nil) != (scenario == "stable") {
					t.Fatalf("uncertain parent accepted: %+v", observed)
				}
			}
			if scenario == "parent-exiting" {
				// The optional parent capture must degrade to pid-only evidence
				// within its probe budget, never spend the aggregate budget the
				// mandatory creator checks need.
				if elapsed >= ownerCaptureBudget {
					t.Fatalf("exiting parent capture ran %v, at or over the %v aggregate budget", elapsed, ownerCaptureBudget)
				}
			}
		})
	}
}

// TestOptionalParentCaptureCannotExhaustAggregateBudget pins the boundary the
// per-probe budget exists for: an optional parent whose capture stays pending
// for an exiting process must not consume the time the mandatory creator
// re-check needs. With the parent read bounded by ownerProbeBudget, the
// re-check still succeeds well inside ownerCaptureBudget; restoring an
// unbounded parent wait makes the capture exceed the aggregate budget, expire
// the context and refuse the registration.
func TestOptionalParentCaptureCannotExhaustAggregateBudget(t *testing.T) {
	now := time.Now()
	self := procidentity.Identity{StartedAt: now, Exe: "/self"}
	parent := procidentity.Identity{StartedAt: now.Add(-time.Hour), Exe: "/parent"}
	topologyCalls := 0
	mandatoryRecheckRan := false
	ports := ownerCapturePorts{
		capture: func(ctx context.Context, pid int) (procidentity.Identity, error) {
			if pid == 42 {
				return self, nil
			}
			// The parent is exiting: a real Capture waits for a completed exit and
			// would otherwise block until the caller's aggregate deadline.
			<-ctx.Done()
			return procidentity.Identity{}, errors.Join(procidentity.ErrProcessExiting, ctx.Err())
		},
		live: func(pid int) (procidentity.Identity, error) {
			if pid == 42 {
				return self, nil
			}
			return procidentity.Identity{}, &procidentity.ProcessStateError{PID: pid, Identity: procidentity.Identity{StartedAt: parent.StartedAt}, Kind: procidentity.ErrProcessExiting}
		},
		topology: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
			topologyCalls++
			if topologyCalls == 2 {
				// The mandatory creator re-check after the optional parent read.
				mandatoryRecheckRan = true
				select {
				case <-ctx.Done():
					return execproc.ProcessIdentity{}, ctx.Err()
				default:
				}
			}
			return execproc.ProcessIdentity{PID: pid, ParentPID: 41, Birth: timefmt.Format(now)}, nil
		},
		budget: 50 * time.Millisecond,
	}

	start := time.Now()
	owner, ppid, observed, err := captureOwnerEvidence(t.Context(), 42, ports)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("optional parent read refused registration after %v: %v", elapsed, err)
	}
	if !mandatoryRecheckRan || topologyCalls != 2 {
		t.Fatalf("mandatory creator re-check did not run: calls=%d recheck=%v", topologyCalls, mandatoryRecheckRan)
	}
	if owner.PID != 42 || ppid != 41 || observed != nil {
		t.Fatalf("exiting parent accepted as identity: owner=%+v ppid=%d observed=%+v", owner, ppid, observed)
	}
	if elapsed >= ownerCaptureBudget {
		t.Fatalf("optional parent read alone exhausted the aggregate budget: elapsed=%v budget=%v", elapsed, ownerCaptureBudget)
	}
}

func TestOwnerSchemaParentCompatibility(t *testing.T) {
	layout, target := ownerTestLayout(t)
	registration, err := RegisterOwner(t.Context(), layout, OwnerTarget{Kind: OwnerWorkspace, Path: target})
	if err != nil {
		t.Fatal(err)
	}
	record := registration.view.Record
	for _, scenario := range []string{"v1", "v2", "unknown-parent", "pid1", "mismatched-parent", "bad-parent-birth", "bad-parent-exe", "missing-ppid", "v1-with-parent"} {
		t.Run(scenario, func(t *testing.T) {
			copy := record
			parent := OwnerProcess{PID: 41, Birth: record.Owner.Birth, Exe: "/parent"}
			copy.Version, copy.ParentPID, copy.Parent = 2, 41, &parent
			switch scenario {
			case "v1":
				copy.Version, copy.ParentPID, copy.Parent = 1, 0, nil
			case "unknown-parent":
				copy.Parent = nil
			case "pid1":
				copy.ParentPID, parent.PID = 1, 1
			case "mismatched-parent":
				parent.PID = 40
			case "bad-parent-birth":
				parent.Birth = "2000-01-01T00:00:00Z"
			case "bad-parent-exe":
				parent.Exe = "relative"
			case "missing-ppid":
				copy.ParentPID = 0
			case "v1-with-parent":
				copy.Version = 1
			}
			wantError := scenario == "mismatched-parent" || scenario == "bad-parent-birth" || scenario == "bad-parent-exe" || scenario == "missing-ppid" || scenario == "v1-with-parent"
			if err := copy.Validate(); (err != nil) != wantError {
				t.Fatalf("schema error=%v wantError=%v", err, wantError)
			}
		})
	}
}

func TestOwnerRegistrationErrorNamesRecordAndPreservesCause(t *testing.T) {
	layout, target := ownerTestLayout(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := RegisterOwner(ctx, layout, OwnerTarget{Kind: OwnerWorkspace, Path: target})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), layout.RuntimeOwners()+string(filepath.Separator)) || !strings.Contains(err.Error(), ".json") {
		t.Fatalf("missing record context or wrapped cause: %v", err)
	}
}

func TestOwnerRegistrationRoundTripAndExactRemoval(t *testing.T) {
	layout, target := ownerTestLayout(t)
	registration, err := RegisterOwner(context.Background(), layout, OwnerTarget{Kind: OwnerWorkspace, Path: target})
	if err != nil {
		t.Fatal(err)
	}
	records, err := ReadOwners(layout)
	if err != nil || len(records) != 1 {
		t.Fatalf("records=%+v err=%v", records, err)
	}
	if records[0].Record.Owner.PID != os.Getpid() || records[0].Record.Targets[0].Inode == 0 {
		t.Fatalf("incomplete owner: %+v", records)
	}
	data, err := json.Marshal(records[0].Record)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["version"] != float64(2) || fields["parent_pid"] != float64(os.Getppid()) || fields["parent"] == nil {
		t.Fatalf("missing creation-time parent evidence: %s", data)
	}
	if err := registration.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(layout.Root, filepath.FromSlash(target))); err != nil {
		t.Fatal("registration removal changed artifact:", err)
	}
	if records, err := ReadOwners(layout); err != nil || len(records) != 0 {
		t.Fatalf("remaining=%v err=%v", records, err)
	}
}

func TestOwnerTargetsRejectPrefixesAndSymlinks(t *testing.T) {
	for _, target := range []OwnerTarget{{Kind: OwnerWorkspace, Path: "workers/secret"}, {Kind: OwnerWorkspace, Path: "workspaces"}, {Kind: OwnerWorkspace, Path: "../escape"}, {Kind: OwnerEffectLock, Path: "adhoc-effect-locks/not-a-hash.lock"}} {
		layout, _ := ownerTestLayout(t)
		if _, err := RegisterOwner(context.Background(), layout, target); err == nil {
			t.Fatalf("accepted %+v", target)
		}
	}
	layout, target := ownerTestLayout(t)
	path := filepath.Join(layout.Root, filepath.FromSlash(target))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), path); err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterOwner(context.Background(), layout, OwnerTarget{Kind: OwnerWorkspace, Path: target}); err == nil {
		t.Fatal("accepted symlink allocation")
	}
}

func TestOwnerReaderRejectsUnknownAndSymlinkMetadata(t *testing.T) {
	for _, content := range []string{`{}`, `{"version":1,"unknown":true}`, strings.Repeat("x", MaxOwnerRecordBytes+1)} {
		layout, _ := ownerTestLayout(t)
		if err := os.Mkdir(layout.RuntimeOwners(), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(layout.RuntimeOwners(), strings.Repeat("c", 32)+".json"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadOwners(layout); err == nil {
			t.Fatal("accepted malformed metadata")
		}
	}
	layout, _ := ownerTestLayout(t)
	if err := os.Symlink(t.TempDir(), layout.RuntimeOwners()); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadOwners(layout); err == nil {
		t.Fatal("followed owner-directory symlink")
	}
}

func TestOwnerReaderSkipsOnlyStrictPendingNames(t *testing.T) {
	for _, name := range []string{
		".pending-" + strings.Repeat("c", 32),
		".pending-", ".pending-" + strings.Repeat("c", 31),
		".pending-" + strings.Repeat("C", 32),
		".pending-" + strings.Repeat("g", 32),
		".pending-" + strings.Repeat("c", 32) + ".json", "unknown",
	} {
		t.Run(name, func(t *testing.T) {
			layout, _ := ownerTestLayout(t)
			if err := os.Mkdir(layout.RuntimeOwners(), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(layout.RuntimeOwners(), name), []byte("incomplete publication"), 0600); err != nil {
				t.Fatal(err)
			}
			records, err := ReadOwners(layout)
			if name == ".pending-"+strings.Repeat("c", 32) {
				if err != nil || len(records) != 0 {
					t.Fatalf("pending publication was read as an owner: %v %v", records, err)
				}
			} else if err == nil {
				t.Fatal("accepted unknown owner metadata name")
			}
		})
	}
}

func TestOwnerRemovalRefusesReplacement(t *testing.T) {
	layout, target := ownerTestLayout(t)
	registration, err := RegisterOwner(context.Background(), layout, OwnerTarget{Kind: OwnerWorkspace, Path: target})
	if err != nil {
		t.Fatal(err)
	}
	records, err := ReadOwners(layout)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(layout.Root, filepath.FromSlash(records[0].Path))
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := registration.Remove(); err == nil {
		t.Fatal("removed replaced registration")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestOwnerRegistrationRejectsExpectedInodeMismatch(t *testing.T) {
	layout, target := ownerTestLayout(t)
	if _, err := RegisterOwner(t.Context(), layout, OwnerTarget{Kind: OwnerWorkspace, Path: target, Inode: 1}); err == nil {
		t.Fatal("registration ignored its caller's pinned inode")
	}
	records, err := ReadOwners(layout)
	if err != nil || len(records) != 0 {
		t.Fatalf("mismatched inode was published: %v %v", records, err)
	}
}

// TestCaptureOwnerEvidenceNamesSlowProbe reproduces an owner refusal caused by
// a stalled probe and requires the refusal to name the probe in its typed
// reason. A slow optional parent capture must instead degrade to pid-only
// evidence rather than refuse the registration.
func TestCaptureOwnerEvidenceNamesSlowProbe(t *testing.T) {
	now := time.Now()
	self := procidentity.Identity{StartedAt: now, Exe: "/self"}
	parent := procidentity.Identity{StartedAt: now.Add(-time.Hour), Exe: "/parent"}
	topologyRow := func(pid int) execproc.ProcessIdentity {
		return execproc.ProcessIdentity{PID: pid, ParentPID: 41, Birth: timefmt.Format(now)}
	}
	// stalled blocks until its probe context ends, like the waiting
	// procidentity.Capture held off by a starved scheduler.
	stalled := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	basePorts := func() ownerCapturePorts {
		return ownerCapturePorts{
			capture: func(_ context.Context, pid int) (procidentity.Identity, error) {
				if pid == 42 {
					return self, nil
				}
				return parent, nil
			},
			live: func(pid int) (procidentity.Identity, error) {
				if pid == 42 {
					return self, nil
				}
				return parent, nil
			},
			topology: func(_ context.Context, pid int) (execproc.ProcessIdentity, error) { return topologyRow(pid), nil },
			budget:   20 * time.Millisecond,
		}
	}

	t.Run("self capture", func(t *testing.T) {
		ports := basePorts()
		ports.capture = func(ctx context.Context, _ int) (procidentity.Identity, error) {
			return procidentity.Identity{}, stalled(ctx)
		}
		_, _, _, err := captureOwnerEvidence(t.Context(), 42, ports)
		requireSlowProbeRefusal(t, err, ownerProbeSelfCapture)
	})
	t.Run("creator topology", func(t *testing.T) {
		ports := basePorts()
		calls := 0
		ports.topology = func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
			calls++
			if calls == 1 {
				return execproc.ProcessIdentity{}, stalled(ctx)
			}
			return topologyRow(pid), nil
		}
		_, _, _, err := captureOwnerEvidence(t.Context(), 42, ports)
		requireSlowProbeRefusal(t, err, ownerProbeTopology)
	})
	t.Run("parent capture records pid only", func(t *testing.T) {
		ports := basePorts()
		ports.capture = func(ctx context.Context, pid int) (procidentity.Identity, error) {
			if pid == 42 {
				return self, nil
			}
			return procidentity.Identity{}, stalled(ctx)
		}
		owner, ppid, observed, err := captureOwnerEvidence(t.Context(), 42, ports)
		if err != nil {
			t.Fatalf("optional parent timeout must not refuse registration: %v", err)
		}
		if owner.PID != 42 || ppid != 41 || observed != nil {
			t.Fatalf("slow parent accepted as identity: owner=%+v ppid=%d observed=%+v", owner, ppid, observed)
		}
	})
}

func requireSlowProbeRefusal(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("slow %s probe was not refused", want)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("refusal lost the deadline cause: %v", err)
	}
	var timeout *ownerProbeTimeoutError
	if !errors.As(err, &timeout) {
		t.Fatalf("refusal is not typed with the slow probe: %v", err)
	}
	if timeout.Probe != want {
		t.Fatalf("typed probe = %q, want %q", timeout.Probe, want)
	}
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("refusal %q does not name the slow probe %q", err, want)
	}
}
