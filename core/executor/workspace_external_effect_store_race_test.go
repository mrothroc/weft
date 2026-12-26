package executor

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/gate"
)

type strictReadLogRecord struct {
	Msg         string `json:"msg"`
	Read        string `json:"read"`
	Attempt     int    `json:"attempt"`
	MaxAttempts int    `json:"max_attempts"`
	Outcome     string `json:"outcome"`
	Movement    string `json:"movement"`
}

func captureStrictReadLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func parseStrictReadLogs(t *testing.T, buf *bytes.Buffer, readName string) []strictReadLogRecord {
	t.Helper()
	var out []strictReadLogRecord
	scanner := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec strictReadLogRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if rec.Msg == "external effect strict git read" && (readName == "" || rec.Read == readName) {
			out = append(out, rec)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func readCountFile(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("parse count %q: %v", string(data), err)
	}
	return n
}

func installGitWrapper(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	path := filepath.Join(bin, "git")
	if err := os.WriteFile(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestStoreViewMovementDetection(t *testing.T) {
	_, repo, _ := worktreeCharacterizationRepo(t)
	objects, err := filepath.EvalSymlinks(filepath.Join(repo, ".git", "objects"))
	if err != nil {
		t.Fatal(err)
	}
	// Quiescent control.
	v1, err := snapshotObjectStoreView([]string{objects})
	if err != nil {
		t.Fatal(err)
	}
	v2, err := snapshotObjectStoreView([]string{objects})
	if err != nil {
		t.Fatal(err)
	}
	if moved, kind := objectStoreViewMoved(v1, v2); moved || kind != "none" {
		t.Fatalf("quiescent store reported movement: moved=%v kind=%q", moved, kind)
	}

	// Adding a new loose object (sibling git commit) must not count as movement.
	managedCommit(t, repo, "sibling-loose")
	v3, err := snapshotObjectStoreView([]string{objects})
	if err != nil {
		t.Fatal(err)
	}
	if moved, kind := objectStoreViewMoved(v2, v3); moved || kind != "none" {
		t.Fatalf("loose addition alone counted as movement: moved=%v kind=%q", moved, kind)
	}

	// Repack + prune loose objects must prove movement.
	worktreeCharacterizationGit(t, repo, "repack", "-a", "-d", "-q")
	v4, err := snapshotObjectStoreView([]string{objects})
	if err != nil {
		t.Fatal(err)
	}
	if moved, kind := objectStoreViewMoved(v3, v4); !moved || kind != "pack_and_loose_changed" {
		t.Fatalf("repack -a -d not classified as pack_and_loose_changed: moved=%v kind=%q", moved, kind)
	}

	// Pure loose pruning (pre-existing pack already holds objects, only loose deleted).
	managedCommit(t, repo, "extra-loose")
	worktreeCharacterizationGit(t, repo, "repack", "-a", "-q")
	v5, err := snapshotObjectStoreView([]string{objects})
	if err != nil {
		t.Fatal(err)
	}
	worktreeCharacterizationGit(t, repo, "prune-packed", "-q")
	v6, err := snapshotObjectStoreView([]string{objects})
	if err != nil {
		t.Fatal(err)
	}
	if moved, kind := objectStoreViewMoved(v5, v6); !moved || kind != "loose_pruned" {
		t.Fatalf("prune-packed not classified as loose_pruned: moved=%v kind=%q", moved, kind)
	}

	// Volatile snapshot (published pack vanished mid-snapshot).
	vVolatile := &effectObjectStoreView{volatile: true}
	if moved, kind := objectStoreViewMoved(v6, vVolatile); !moved || kind != "pack_vanished" {
		t.Fatalf("volatile view not classified as pack_vanished: moved=%v kind=%q", moved, kind)
	}

	// Exact set diff catches loose removal even when another loose object is added in the same shard.
	beforeSameCount := &effectObjectStoreView{
		shards: map[effectShardKey]effectLooseShard{
			{dir: objects, shard: "ab"}: {count: 2, names: []string{strings.Repeat("a", 38), strings.Repeat("b", 38)}},
		},
	}
	afterSameCount := &effectObjectStoreView{
		shards: map[effectShardKey]effectLooseShard{
			{dir: objects, shard: "ab"}: {count: 2, names: []string{strings.Repeat("a", 38), strings.Repeat("c", 38)}},
		},
	}
	if moved, kind := objectStoreViewMoved(beforeSameCount, afterSameCount); !moved || kind != "loose_pruned" {
		t.Fatalf("same-count loose swap not detected as loose_pruned: moved=%v kind=%q", moved, kind)
	}
}

// TestStoreRacePostcheckRetriesOnConcurrentRepack is the deterministic H1
// regression: a real `git repack -a -d` runs during a strict delta-postcheck
// read (local-destination closure, managed-repo inventory, and foreign-worktree
// closure) while the first read hits the loose-mmap ENOENT window. Without the
// bounded movement retry, the run fails with attribution_unavailable; with the
// fix, the retry succeeds and logs each attempt via slog.
func TestStoreRacePostcheckRetriesOnConcurrentRepack(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("local_destination_closure_repack", func(t *testing.T) {
		_, ws := resultFixture(t)
		_, remote, _ := worktreeCharacterizationRepo(t)
		managedCommit(t, remote, "foreign-base")
		worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
		worktreeCharacterizationGit(t, ws.RootDir, "fetch", "-q", "origin")

		remoteCanonical, err := filepath.EvalSymlinks(remote)
		if err != nil {
			t.Fatal(err)
		}
		stateDir := t.TempDir()
		armed := filepath.Join(stateDir, "armed")
		countFile := filepath.Join(stateDir, "fsck.count")

		// Deterministic seam around a real `git repack -a -d`: on the first
		// postcheck fsck against the local-file destination (where no weft
		// common-directory lock is ever taken), execute a real repack -a -d
		// so loose objects are packed and pruned on disk, then exit 1 as git
		// fsck does when a loose file disappears between readdir and mmap.
		// Subsequent fsck invocations run real git fsck unmodified.
		script := "#!/bin/sh\n" +
			"real=" + effectShellQuote(realGit) + "\n" +
			"target=" + effectShellQuote(remoteCanonical) + "\n" +
			"armed=" + effectShellQuote(armed) + "\n" +
			"count=" + effectShellQuote(countFile) + "\n" +
			"cwd=$(pwd -P)\n" +
			"case \" $* \" in\n" +
			"  *\" fsck \"*)\n" +
			"    if [ \"$cwd\" = \"$target\" ] && [ -f \"$armed\" ]; then\n" +
			"      n=0; [ -f \"$count\" ] && n=$(cat \"$count\"); n=$((n + 1)); printf '%s' \"$n\" > \"$count\"\n" +
			"      if [ \"$n\" -eq 1 ]; then\n" +
			"        \"$real\" -C \"$target\" repack -a -d -q || exit 2\n" +
			"        printf 'error: unable to mmap loose object: No such file or directory\\n' >&2\n" +
			"        exit 1\n" +
			"      fi\n" +
			"    fi\n" +
			"    ;;\n" +
			"esac\n" +
			"exec \"$real\" \"$@\"\n"
		installGitWrapper(t, script)

		logs := captureStrictReadLogs(t)
		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			managedCommit(t, w.RootDir, "local-only")
			// Foreign actor advances origin; creates loose objects in origin.
			managedCommit(t, remote, "foreign-advance")
			if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
				t.Fatal(err)
			}
			return gate.StageOutput{Data: "ok"}, nil
		}}

		out, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		if err != nil || out.Data != "ok" {
			t.Fatalf("local destination closure failed under concurrent repack: out=%+v err=%v", out, err)
		}
		if got := readCountFile(t, countFile); got != 2 {
			t.Fatalf("destination fsck count = %d, want 2 (1 raced + 1 clean retry)", got)
		}
		recs := parseStrictReadLogs(t, logs, "target_closure")
		if !slices.ContainsFunc(recs, func(r strictReadLogRecord) bool {
			return r.Attempt == 1 && r.Outcome == "retry_after_movement" && r.Movement != "none" && r.Movement != ""
		}) {
			t.Fatalf("missing attempt=1 retry_after_movement log for target_closure: %+v", recs)
		}
		if !slices.ContainsFunc(recs, func(r strictReadLogRecord) bool {
			return r.Attempt == 2 && r.Outcome == "ok"
		}) {
			t.Fatalf("missing attempt=2 ok log for target_closure: %+v", recs)
		}
	})

	t.Run("managed_inventory_repack_without_worktree_lock", func(t *testing.T) {
		_, ws := resultFixture(t)
		_, remote, _ := worktreeCharacterizationRepo(t)
		managedCommit(t, remote, "foreign-base")
		worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)

		wsCanonical, err := filepath.EvalSymlinks(ws.RootDir)
		if err != nil {
			t.Fatal(err)
		}
		stateDir := t.TempDir()
		armed := filepath.Join(stateDir, "armed")
		countFile := filepath.Join(stateDir, "fsck.count")

		script := "#!/bin/sh\n" +
			"real=" + effectShellQuote(realGit) + "\n" +
			"target=" + effectShellQuote(wsCanonical) + "\n" +
			"armed=" + effectShellQuote(armed) + "\n" +
			"count=" + effectShellQuote(countFile) + "\n" +
			"cwd=$(pwd -P)\n" +
			"case \" $* \" in\n" +
			"  *\" fsck \"*)\n" +
			"    if [ \"$cwd\" = \"$target\" ] && [ -f \"$armed\" ]; then\n" +
			"      n=0; [ -f \"$count\" ] && n=$(cat \"$count\"); n=$((n + 1)); printf '%s' \"$n\" > \"$count\"\n" +
			"      if [ \"$n\" -eq 1 ]; then\n" +
			"        \"$real\" -C \"$target\" repack -a -d -q || exit 2\n" +
			"        printf 'error: unable to mmap loose object: No such file or directory\\n' >&2\n" +
			"        exit 1\n" +
			"      fi\n" +
			"    fi\n" +
			"    ;;\n" +
			"esac\n" +
			"exec \"$real\" \"$@\"\n"
		installGitWrapper(t, script)

		logs := captureStrictReadLogs(t)
		var releaseLock func()
		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			managedCommit(t, w.RootDir, "local-loose")
			managedCommit(t, remote, "foreign-advance")
			// Hold the common-directory lock across postcheck to prove that
			// integrity() bypasses weft-worktree.lock when object-store movement
			// is proven (instead of waiting on the worktree allocator lock).
			unlock, lockErr := lockWorktreeCommonDirectory(t.Context(), w.ManagedIdentity.RepositoryCommonDir)
			if lockErr != nil {
				t.Fatal(lockErr)
			}
			releaseLock = unlock
			if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
				t.Fatal(err)
			}
			return gate.StageOutput{Data: "ok"}, nil
		}}
		defer func() {
			if releaseLock != nil {
				releaseLock()
			}
		}()

		// Do not impose tight ExternalEffectCheckOptions here: a short
		// EndpointTimeout (2s) also bounded the baseline ref advertisement read,
		// which is unrelated to the postcheck lock bypass and flaked under host
		// load. This call returns only after postcheck, so the lock acquired in
		// the engine stays held across the strict reads; success and the
		// object_inventory retry logs below prove integrity() bypassed the lock.
		// The production defaults still make a mutation that waits on the lock
		// fail on its deadline.
		out, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		if err != nil || out.Data != "ok" {
			t.Fatalf("managed inventory failed under concurrent repack: out=%+v err=%v", out, err)
		}
		if got := readCountFile(t, countFile); got != 2 {
			t.Fatalf("managed fsck count = %d, want 2", got)
		}
		recs := parseStrictReadLogs(t, logs, "object_inventory")
		if !slices.ContainsFunc(recs, func(r strictReadLogRecord) bool {
			return r.Attempt == 1 && r.Outcome == "retry_after_movement"
		}) || !slices.ContainsFunc(recs, func(r strictReadLogRecord) bool {
			return r.Attempt == 2 && r.Outcome == "ok"
		}) {
			t.Fatalf("missing expected object_inventory retry logs: %+v", recs)
		}
	})

	t.Run("worktree_closure_repack", func(t *testing.T) {
		_, ws := resultFixture(t)
		_, remote, _ := worktreeCharacterizationRepo(t)
		managedCommit(t, remote, "foreign-base")
		worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
		sibling := filepath.Join(t.TempDir(), "sibling")
		worktreeCharacterizationGit(t, ws.RootDir, "worktree", "add", "-q", "-b", "sibling-branch", sibling, "HEAD")

		wsCanonical, err := filepath.EvalSymlinks(ws.RootDir)
		if err != nil {
			t.Fatal(err)
		}
		stateDir := t.TempDir()
		armed := filepath.Join(stateDir, "armed")
		countFile := filepath.Join(stateDir, "revlist.count")

		script := "#!/bin/sh\n" +
			"real=" + effectShellQuote(realGit) + "\n" +
			"target=" + effectShellQuote(wsCanonical) + "\n" +
			"armed=" + effectShellQuote(armed) + "\n" +
			"count=" + effectShellQuote(countFile) + "\n" +
			"cwd=$(pwd -P)\n" +
			"case \" $* \" in\n" +
			"  *\" rev-list \"*\"--stdin\"*)\n" +
			"    if [ \"$cwd\" = \"$target\" ] && [ -f \"$armed\" ]; then\n" +
			"      n=0; [ -f \"$count\" ] && n=$(cat \"$count\"); n=$((n + 1)); printf '%s' \"$n\" > \"$count\"\n" +
			"      if [ \"$n\" -eq 2 ]; then\n" +
			"        \"$real\" -C \"$target\" repack -a -d -q || exit 2\n" +
			"        printf 'fatal: packfile disappeared during rev-list\\n' >&2\n" +
			"        exit 128\n" +
			"      fi\n" +
			"    fi\n" +
			"    ;;\n" +
			"esac\n" +
			"exec \"$real\" \"$@\"\n"
		installGitWrapper(t, script)

		logs := captureStrictReadLogs(t)
		engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
			// Sibling commits a novel object into the shared store and pushes it to origin.
			managedCommit(t, sibling, "sibling-novel")
			worktreeCharacterizationGit(t, sibling, "push", "-q", remote, "HEAD:refs/heads/sibling-branch")
			if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
				t.Fatal(err)
			}
			return gate.StageOutput{Data: "ok"}, nil
		}}

		out, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
		if err != nil || out.Data != "ok" {
			t.Fatalf("worktreeClosure did not recover from concurrent repack: out=%+v err=%v", out, err)
		}
		recs := parseStrictReadLogs(t, logs, "worktree_closure")
		if !slices.ContainsFunc(recs, func(r strictReadLogRecord) bool {
			return r.Attempt == 1 && r.Outcome == "retry_after_movement"
		}) || !slices.ContainsFunc(recs, func(r strictReadLogRecord) bool {
			return r.Attempt == 2 && r.Outcome == "ok"
		}) {
			t.Fatalf("missing expected worktree_closure retry logs: %+v", recs)
		}
	})
}

// TestStoreRaceCorruptionPositiveControls verifies that real store corruption
// (loose blob, loose commit, truncated pack index, and corruption alongside a
// sibling adding a new loose object) always fails closed as
// attribution_unavailable and is NEVER retried as object-store movement.
func TestStoreRaceCorruptionPositiveControls(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		corrupt func(t *testing.T, ws *Workspace)
		addAtom bool
	}{
		{
			name: "corrupt_loose_blob",
			corrupt: func(t *testing.T, ws *Workspace) {
				managedCommit(t, ws.RootDir, "blob-file")
				blob := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD:blob-file")
				objects := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
				p := filepath.Join(objects, blob[:2], blob[2:])
				if err := os.Chmod(p, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("invalid zlib bytes"), 0600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_loose_commit",
			corrupt: func(t *testing.T, ws *Workspace) {
				managedCommit(t, ws.RootDir, "commit-file")
				commit := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
				objects := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
				p := filepath.Join(objects, commit[:2], commit[2:])
				if err := os.Chmod(p, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("invalid zlib bytes"), 0600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "truncated_pack_index",
			corrupt: func(t *testing.T, ws *Workspace) {
				managedCommit(t, ws.RootDir, "packed-file")
				worktreeCharacterizationGit(t, ws.RootDir, "repack", "-a", "-d", "-q")
				objects := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
				matches, err := filepath.Glob(filepath.Join(objects, "pack", "pack-*.idx"))
				if err != nil || len(matches) == 0 {
					t.Fatalf("no pack index found: %v %v", matches, err)
				}
				if err := os.Chmod(matches[0], 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(matches[0], []byte("corrupt"), 0600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "corrupt_loose_blob_with_sibling_loose_addition",
			corrupt: func(t *testing.T, ws *Workspace) {
				managedCommit(t, ws.RootDir, "blob-file-sib")
				blob := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD:blob-file-sib")
				objects := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
				p := filepath.Join(objects, blob[:2], blob[2:])
				if err := os.Chmod(p, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("invalid zlib bytes"), 0600); err != nil {
					t.Fatal(err)
				}
			},
			addAtom: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ws := resultFixture(t)
			_, remote, _ := worktreeCharacterizationRepo(t)
			managedCommit(t, remote, "foreign-base")
			worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)

			armedPath := ""
			if tc.addAtom {
				wsCanonical, err := filepath.EvalSymlinks(ws.RootDir)
				if err != nil {
					t.Fatal(err)
				}
				armedPath = filepath.Join(t.TempDir(), "armed")
				script := "#!/bin/sh\n" +
					"real=" + effectShellQuote(realGit) + "\n" +
					"target=" + effectShellQuote(wsCanonical) + "\n" +
					"armed=" + effectShellQuote(armedPath) + "\n" +
					"cwd=$(pwd -P)\n" +
					"case \" $* \" in\n" +
					"  *\" fsck \"*)\n" +
					"    if [ \"$cwd\" = \"$target\" ] && [ -f \"$armed\" ]; then\n" +
					"      printf 'sibling-new-object-%s' \"$$\" | \"$real\" -C \"$target\" hash-object -w --stdin >/dev/null 2>&1 || true\n" +
					"    fi\n" +
					"    ;;\n" +
					"esac\n" +
					"exec \"$real\" \"$@\"\n"
				installGitWrapper(t, script)
			}

			logs := captureStrictReadLogs(t)
			engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
				// Advance remote so postcheck must evaluate the delta (strict path).
				managedCommit(t, remote, "foreign-advance")
				tc.corrupt(t, w)
				if armedPath != "" {
					if err := os.WriteFile(armedPath, []byte("1"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				return gate.StageOutput{Data: "must not escape"}, nil
			}}

			out, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
			var recovery *ExternalEffectRecoveryError
			if !errors.As(err, &recovery) || recovery.Evidence.Reason != "attribution_unavailable" || out.Data != nil {
				t.Fatalf("corrupt store did not fail closed with attribution_unavailable: out=%+v err=%v", out, err)
			}
			recs := parseStrictReadLogs(t, logs, "object_inventory")
			// Expect baseline (attempt=1 ok) and postcheck (attempt=1 failed, movement=none),
			// with ZERO retry_after_movement entries and ZERO attempt>1 entries.
			failedCount := 0
			for _, rec := range recs {
				if rec.Attempt > 1 || rec.Outcome == "retry_after_movement" {
					t.Fatalf("corrupt store was retried as movement: %+v", recs)
				}
				if rec.Outcome == "failed" {
					failedCount++
					if rec.Movement != "none" {
						t.Fatalf("corrupt store reported movement=%q, want none", rec.Movement)
					}
				}
			}
			if failedCount != 1 {
				t.Fatalf("object_inventory failed log count = %d, want 1; logs=%+v", failedCount, recs)
			}
		})
	}
}

// TestStoreRaceBoundedRetryCap proves that continuous object-store movement on
// every attempt stops after exactly 3 attempts (1 initial + 2 retries) and
// fails closed with attribution_unavailable.
func TestStoreRaceBoundedRetryCap(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	_, ws := resultFixture(t)
	_, remote, _ := worktreeCharacterizationRepo(t)
	managedCommit(t, remote, "foreign-base")
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
	worktreeCharacterizationGit(t, ws.RootDir, "fetch", "-q", "origin")

	remoteCanonical, err := filepath.EvalSymlinks(remote)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	armed := filepath.Join(stateDir, "armed")
	countFile := filepath.Join(stateDir, "fsck.count")

	// On every fsck against origin, create a new loose object and repack -a -d
	// so every attempt observes genuine pack+loose movement, then exit 1.
	// Safety stop at 6 calls so an unbounded mutant fails fast instead of hanging.
	script := "#!/bin/sh\n" +
		"real=" + effectShellQuote(realGit) + "\n" +
		"target=" + effectShellQuote(remoteCanonical) + "\n" +
		"armed=" + effectShellQuote(armed) + "\n" +
		"count=" + effectShellQuote(countFile) + "\n" +
		"cwd=$(pwd -P)\n" +
		"case \" $* \" in\n" +
		"  *\" fsck \"*)\n" +
		"    if [ \"$cwd\" = \"$target\" ] && [ -f \"$armed\" ]; then\n" +
		"      n=0; [ -f \"$count\" ] && n=$(cat \"$count\"); n=$((n + 1)); printf '%s' \"$n\" > \"$count\"\n" +
		"      if [ \"$n\" -le 6 ]; then\n" +
		"        printf 'churn-%s' \"$n\" | \"$real\" -C \"$target\" hash-object -w --stdin >/dev/null || exit 2\n" +
		"        \"$real\" -C \"$target\" repack -a -d -q || exit 2\n" +
		"        printf 'error: unable to mmap loose object: No such file or directory\\n' >&2\n" +
		"        exit 1\n" +
		"      fi\n" +
		"    fi\n" +
		"    ;;\n" +
		"esac\n" +
		"exec \"$real\" \"$@\"\n"
	installGitWrapper(t, script)

	logs := captureStrictReadLogs(t)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "local-only")
		managedCommit(t, remote, "foreign-advance")
		if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
		return gate.StageOutput{Data: "must not escape"}, nil
	}}

	out, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var recovery *ExternalEffectRecoveryError
	if !errors.As(err, &recovery) || recovery.Evidence.Reason != "attribution_unavailable" || out.Data != nil {
		t.Fatalf("continuous churn did not fail closed with attribution_unavailable: out=%+v err=%v", out, err)
	}
	if got := readCountFile(t, countFile); got != 3 {
		t.Fatalf("destination fsck count = %d, want exactly 3 bounded attempts", got)
	}
	recs := parseStrictReadLogs(t, logs, "target_closure")
	// Filter to the destination closure's retry sequence (attempts 1, 2, 3).
	var attempts []int
	for _, r := range recs {
		if r.Outcome == "retry_after_movement" || (r.Outcome == "failed" && r.Attempt == 3) {
			attempts = append(attempts, r.Attempt)
		}
	}
	if !slices.Equal(attempts, []int{1, 2, 3}) {
		t.Fatalf("target_closure attempt sequence = %v, want [1 2 3]; all logs=%+v", attempts, recs)
	}
}

// TestStoreRaceIdentityChangeRefusesRetry proves that if repository identity
// changes (here, objects/info/alternates changes) during a failed strict read,
// even alongside a real repack, the reader refuses to retry and fails closed.
func TestStoreRaceIdentityChangeRefusesRetry(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	_, ws := resultFixture(t)
	_, remote, _ := worktreeCharacterizationRepo(t)
	managedCommit(t, remote, "foreign-base")
	worktreeCharacterizationGit(t, ws.RootDir, "remote", "add", "origin", remote)
	worktreeCharacterizationGit(t, ws.RootDir, "fetch", "-q", "origin")

	// Prepare a valid alternate object directory so identity() succeeds after mutation
	// with a DIFFERENT identity digest.
	_, altRepo, _ := worktreeCharacterizationRepo(t)
	altObjects, err := filepath.EvalSymlinks(filepath.Join(altRepo, ".git", "objects"))
	if err != nil {
		t.Fatal(err)
	}
	remoteCanonical, err := filepath.EvalSymlinks(remote)
	if err != nil {
		t.Fatal(err)
	}
	remoteObjects := filepath.Join(remoteCanonical, ".git", "objects")
	stateDir := t.TempDir()
	armed := filepath.Join(stateDir, "armed")
	countFile := filepath.Join(stateDir, "fsck.count")

	script := "#!/bin/sh\n" +
		"real=" + effectShellQuote(realGit) + "\n" +
		"target=" + effectShellQuote(remoteCanonical) + "\n" +
		"alt=" + effectShellQuote(altObjects) + "\n" +
		"altfile=" + effectShellQuote(filepath.Join(remoteObjects, "info", "alternates")) + "\n" +
		"armed=" + effectShellQuote(armed) + "\n" +
		"count=" + effectShellQuote(countFile) + "\n" +
		"cwd=$(pwd -P)\n" +
		"case \" $* \" in\n" +
		"  *\" fsck \"*)\n" +
		"    if [ \"$cwd\" = \"$target\" ] && [ -f \"$armed\" ]; then\n" +
		"      n=0; [ -f \"$count\" ] && n=$(cat \"$count\"); n=$((n + 1)); printf '%s' \"$n\" > \"$count\"\n" +
		"      if [ \"$n\" -eq 1 ]; then\n" +
		"        \"$real\" -C \"$target\" repack -a -d -q || exit 2\n" +
		"        mkdir -p \"$(dirname \"$altfile\")\"\n" +
		"        printf '%s\\n' \"$alt\" > \"$altfile\"\n" +
		"        printf 'error: unable to mmap loose object: No such file or directory\\n' >&2\n" +
		"        exit 1\n" +
		"      fi\n" +
		"    fi\n" +
		"    ;;\n" +
		"esac\n" +
		"exec \"$real\" \"$@\"\n"
	installGitWrapper(t, script)

	logs := captureStrictReadLogs(t)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "local-only")
		managedCommit(t, remote, "foreign-advance")
		if err := os.WriteFile(armed, []byte("1"), 0600); err != nil {
			t.Fatal(err)
		}
		return gate.StageOutput{Data: "must not escape"}, nil
	}}

	out, err := executeObservedFixture(t.Context(), t.Context(), engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	var recovery *ExternalEffectRecoveryError
	if !errors.As(err, &recovery) || recovery.Evidence.Reason != "attribution_unavailable" || out.Data != nil {
		t.Fatalf("identity change during failed read did not fail closed: out=%+v err=%v", out, err)
	}
	if got := readCountFile(t, countFile); got != 1 {
		t.Fatalf("destination fsck count = %d, want 1 (must not retry after identity change)", got)
	}
	for _, r := range parseStrictReadLogs(t, logs, "target_closure") {
		if r.Outcome == "retry_after_movement" || r.Attempt > 1 {
			t.Fatalf("retried despite identity change: %+v", r)
		}
	}
}
