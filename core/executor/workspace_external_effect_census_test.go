package executor

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

func effectCensusShim(t *testing.T, ws *Workspace, pattern, action string) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	receipt := filepath.Join(bin, "entered")
	wrapper := fmt.Sprintf("#!/bin/sh\nif [ \"$(pwd -P)\" = %s ]; then\ncase \" $* \" in\n%s) printf 'entered\\n' >> %s; %s ;;\nesac\nfi\nexec %s \"$@\"\n",
		effectShellQuote(ws.RootDir), pattern, effectShellQuote(receipt), action, effectShellQuote(git))
	baselineWrite(t, filepath.Join(bin, "git"), []byte(wrapper), 0700)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return receipt
}

func runCensusFixture(ctx context.Context, ws *Workspace, engine *flatProbeEngine) error {
	_, err := executeObservedFixture(ctx, ctx, engine, effectLease(ws), ws, ExternalEffectInvocation{Required: true})
	return err
}

func TestExternalEffectBaselineAvoidsFullScan(t *testing.T) {
	_, ws := resultFixture(t)
	remote := filepath.Join(t.TempDir(), "origin.git")
	baselineGit(t, ws.RootDir, "init", "-q", "--bare", remote)
	baselineGit(t, ws.RootDir, "remote", "add", "origin", remote)
	receipt := effectCensusShim(t, ws, `*" fsck --full --strict "*`, "exec sleep 60")
	ctx := WithExternalEffectCheckOptions(t.Context(), ExternalEffectCheckOptions{Timeout: 3 * time.Second})
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "local result")
		return gate.StageOutput{}, nil
	}}
	err := runCensusFixture(ctx, ws, engine)
	if _, statErr := os.Stat(receipt); !os.IsNotExist(statErr) {
		var unavailable *ExternalEffectCheckError
		if !errors.As(err, &unavailable) || !errors.Is(err, context.DeadlineExceeded) || engine.calls != 0 ||
			unavailable.Evidence.Reason != "baseline_unreadable" {
			t.Fatalf("slow full scan produced the wrong failure: engine_calls=%d outcome=%v", engine.calls, err)
		}
		var event EscalationEvent
		source := &MockTaskSource{EscalateFn: func(_ context.Context, _ string, escalation EscalationEvent) error {
			event = escalation
			return nil
		}}
		lease := effectLease(ws)
		finalizer := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: lease, Source: source})
		handled, finalErr := FinalizeExternalEffect(ctx, finalizer, lease, ws, err)
		if !handled || source.EscalateCalls != 1 || event.Reason != "EXTERNAL_EFFECT_CHECK_UNAVAILABLE" || !errors.Is(finalErr, unavailable) {
			t.Fatalf("slow full scan did not escalate: reports=%d reason=%s outcome=%v", source.EscalateCalls, event.Reason, finalErr)
		}
		t.Fatalf("full integrity scan entered: engine_calls=%d outcome=%v", engine.calls, err)
	}
	if err != nil || engine.calls != 1 {
		t.Fatalf("healthy baseline did not settle: engine_calls=%d outcome=%v", engine.calls, err)
	}
}

func TestExternalEffectCensusTimeoutNamesRead(t *testing.T) {
	_, ws := resultFixture(t)
	receipt := effectCensusShim(t, ws, `*" cat-file --batch-all-objects "*`, "exec sleep 60")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	ctx = WithExternalEffectCheckOptions(ctx, ExternalEffectCheckOptions{Timeout: 10 * time.Second})
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
	err := runCensusFixture(ctx, ws, engine)
	if _, statErr := os.Stat(receipt); statErr != nil {
		t.Fatalf("inventory blocker not reached: %v", statErr)
	}
	var unavailable *ExternalEffectCheckError
	if !errors.As(err, &unavailable) || !errors.Is(err, context.DeadlineExceeded) || engine.calls != 0 ||
		unavailable.Evidence.Reason != "baseline_unreadable" {
		t.Fatalf("wrong timeout outcome: engine_calls=%d err=%v", engine.calls, err)
	}
	for _, output := range []string{unavailable.Error(), effectTerminalQuestion("EXTERNAL_EFFECT_CHECK_UNAVAILABLE", unavailable.Evidence, unavailable)} {
		for _, want := range []string{"phase=baseline", "read=object_inventory", "deadline=" + deadline.UTC().Format(time.RFC3339Nano)} {
			if !strings.Contains(output, want) {
				t.Errorf("timeout outcome missing %q: %s", want, output)
			}
		}
	}
}

func TestExternalEffectCensusRejectsCorruption(t *testing.T) {
	for _, kind := range []string{"missing_base_blob", "wrong_commit_hash", "wrong_detached_hash", "pack", "index"} {
		t.Run(kind, func(t *testing.T) {
			ws := effectCensusBaseFixture(t)
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
				return gate.StageOutput{}, nil
			}}
			if err := runCensusFixture(t.Context(), ws, engine); err != nil {
				t.Fatalf("clean control: %v", err)
			}
			objects := baselineGit(t, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
			oid := ws.ManagedIdentity.BaseCommit
			switch kind {
			case "missing_base_blob":
				blob := baselineGit(t, ws.RootDir, "rev-parse", oid+":fixture-content")
				if err := os.Remove(filepath.Join(objects, blob[:2], blob[2:])); err != nil {
					t.Fatal(err)
				}
			case "wrong_commit_hash", "wrong_detached_hash":
				tree := baselineGit(t, ws.RootDir, "rev-parse", "HEAD^{tree}")
				if kind == "wrong_detached_hash" {
					oid = effectCommitTree(t, ws.RootDir, tree, "unreferenced victim", oid)
				}
				other := effectCommitTree(t, ws.RootDir, tree, "different contents", oid)
				target := filepath.Join(objects, oid[:2], oid[2:])
				if err := os.Remove(target); err != nil {
					t.Fatal(err)
				}
				if err := copyFile(filepath.Join(objects, other[:2], other[2:]), target, 0600); err != nil {
					t.Fatal(err)
				}
			default:
				pack := addDetachedCensusPack(t, ws, objects)
				path := pack + ".pack"
				offset := 12 // The first object's encoded bytes, outside the pack header.
				if kind == "index" {
					path = pack + ".idx"
					offset = 8 + 256*4 + 20 // First v2 CRC, after the only SHA-1 name.
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				data[offset] ^= 1
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				baselineWrite(t, path, data, 0600)
			}
			err := runCensusFixture(t.Context(), ws, engine)
			var unavailable *ExternalEffectCheckError
			if !errors.As(err, &unavailable) || unavailable.Evidence.Reason != "baseline_unreadable" || engine.calls != 1 {
				t.Fatalf("corrupt %s admitted: engine_calls=%d outcome=%v", kind, engine.calls, err)
			}
		})
	}
}

func effectCensusBaseFixture(t *testing.T) *Workspace {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	p, source, _ := managedWorktreeFixture(t)
	managedCommit(t, source, "fixture-content")
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "fixture-run", Lease: managedTestLease().Ref, TaskID: "census-fixture", RepoURL: source})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Cleanup(context.Background(), ws) })
	return ws
}

func addDetachedCensusPack(t *testing.T, ws *Workspace, objects string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "detached-blob")
	baselineWrite(t, file, []byte("packed census only witness"), 0600)
	oid := baselineGit(t, ws.RootDir, "hash-object", "-w", file)
	prefix := filepath.Join(objects, "pack", "pack")
	cmd := exec.CommandContext(t.Context(), "git", "pack-objects", "--index-version=2", prefix)
	cmd.Dir, cmd.Stdin = ws.RootDir, strings.NewReader(oid+"\n")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("pack detached blob: %v", err)
	}
	source := filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, "objects")
	if err := os.Remove(filepath.Join(source, oid[:2], oid[2:])); err != nil {
		t.Fatal(err)
	}
	return prefix + "-" + strings.TrimSpace(string(output))
}

func TestExternalEffectCensusRejectsOmittedDetachedObject(t *testing.T) {
	_, ws := resultFixture(t)
	other := effectCommitTree(t, ws.RootDir, baselineGit(t, ws.RootDir, "rev-parse", "HEAD^{tree}"), "detached census witness", ws.ManagedIdentity.BaseCommit)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	receipt := effectCensusShim(t, ws, `*" cat-file --batch-all-objects "*`,
		fmt.Sprintf("%s \"$@\" | awk '$0 != \"%s\"'; exit 0", effectShellQuote(git), other))
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
	err = runCensusFixture(t.Context(), ws, engine)
	if _, statErr := os.Stat(receipt); statErr != nil {
		t.Fatal(statErr)
	}
	var unavailable *ExternalEffectCheckError
	if !errors.As(err, &unavailable) || engine.calls != 0 {
		t.Fatalf("incomplete census admitted: engine_calls=%d outcome=%v", engine.calls, err)
	}
	if unavailable.Evidence.ErrorClass != "" || !unavailable.Evidence.ObservationDeadline.IsZero() ||
		!strings.Contains(err.Error(), "phase=baseline read=object_inventory") || strings.Contains(err.Error(), " deadline=") {
		t.Fatalf("non-timeout refusal did not name the inventory read: %v", err)
	}
	var event EscalationEvent
	source := &MockTaskSource{EscalateFn: func(_ context.Context, _ string, escalation EscalationEvent) error {
		event = escalation
		return nil
	}}
	lease := effectLease(ws)
	finalizer := NewRunFinalizer(t.Context(), RunFinalizerConfig{Lease: lease, Source: source})
	handled, finalErr := FinalizeExternalEffect(t.Context(), finalizer, lease, ws, err)
	if !handled || !errors.Is(finalErr, err) || event.Reason != "EXTERNAL_EFFECT_CHECK_UNAVAILABLE" ||
		event.Metadata["external_effect_reason"] != "baseline_unreadable" ||
		event.Metadata["external_effect_phase"] != "baseline" || event.Metadata["external_effect_read"] != "object_inventory" ||
		event.Metadata["external_effect_deadline"] != "" || !strings.Contains(event.Question, "phase=baseline read=object_inventory") {
		t.Fatalf("non-timeout refusal lost terminal diagnostics: event=%+v err=%v", event, finalErr)
	}
}

func TestExternalEffectCensusRefusesUnverifiedRetiredPack(t *testing.T) {
	ws, remote, seed := effectPublicationFixture(t)
	baselineGit(t, ws.RootDir, "update-ref", "refs/fixtures/old-member", seed)
	baselineGit(t, ws.RootDir, "repack", "-ad")
	packDir := filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, "objects", "pack")
	original, err := filepath.Glob(filepath.Join(packDir, "*.pack"))
	if err != nil || len(original) != 1 {
		t.Fatalf("initial pack: %v %v", original, err)
	}
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, w.RootDir, "force-new-pack")
		baselineGit(t, w.RootDir, "repack", "-ad")
		if _, err := os.Stat(original[0]); !os.IsNotExist(err) {
			t.Fatalf("original pack was not retired: %v", err)
		}
		baselineGit(t, remote, "update-ref", "refs/tags/foreign", seed)
		return gate.StageOutput{}, nil
	}}
	err = runCensusFixture(t.Context(), ws, engine)
	var recovery *ExternalEffectRecoveryError
	if !errors.As(err, &recovery) || recovery.Evidence.Reason != "attribution_unavailable" || recovery.Evidence.UnknownChanges != 1 {
		t.Fatalf("retired baseline pack certified a foreign change: %v", err)
	}
}

func TestExternalEffectCensusRetriesChangedStoreView(t *testing.T) {
	for _, activity := range []string{"loose", "repack", "persistent"} {
		t.Run(activity, func(t *testing.T) {
			_, ws := resultFixture(t)
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			once := filepath.Join(t.TempDir(), "once")
			publish := fmt.Sprintf("printf '%%s\\n' \"$$\" | %s hash-object -w --stdin >/dev/null", effectShellQuote(git))
			if activity == "repack" {
				publish = fmt.Sprintf("%s repack -ad", effectShellQuote(git))
			}
			if activity != "persistent" {
				publish = "if [ ! -e " + effectShellQuote(once) + " ]; then touch " + effectShellQuote(once) + "; " + publish + " || exit $?; fi"
			}
			receipt := effectCensusShim(t, ws, `*" cat-file --batch-all-objects "*`,
				fmt.Sprintf("%s \"$@\" || exit $?; %s; exit 0", effectShellQuote(git), publish))
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
				data, err := os.ReadFile(receipt)
				if err != nil || strings.Count(string(data), "entered") != 2 {
					t.Errorf("baseline did not retry exactly once: %q %v", data, err)
				}
				return gate.StageOutput{}, nil
			}}
			err = runCensusFixture(t.Context(), ws, engine)
			if activity == "persistent" {
				var unavailable *ExternalEffectCheckError
				if !errors.As(err, &unavailable) || engine.calls != 0 ||
					!strings.Contains(err.Error(), "phase=baseline read=object_store_fence") {
					t.Fatalf("wrong unstable census outcome: calls=%d err=%v", engine.calls, err)
				}
			} else if err != nil || engine.calls != 1 {
				t.Fatalf("stable retry did not enter engine: %v", err)
			}
		})
	}
}

func TestExternalEffectCensusAdmitsTwoSiblingPublications(t *testing.T) {
	_, ws := resultFixture(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	siblings := t.TempDir()
	step := filepath.Join(siblings, "first-published")
	// Publish one sibling worktree, branch and commit between Git's enumeration
	// and the observer's fence, on each of the first two reads.
	action := fmt.Sprintf(`
%s "$@" || exit $?
if [ ! -e %s ]; then
  slot=1
elif [ ! -e %s ]; then
  slot=2
else
  exit 0
fi
sibling=%s/sibling-$slot
%s worktree add -q -b "weft/lease/sibling-$slot" "$sibling" %s || exit $?
printf 'sibling %%s\n' "$slot" > "$sibling/sibling-result" || exit $?
%s -C "$sibling" add -- sibling-result || exit $?
%s -C "$sibling" -c commit.gpgsign=false -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm "sibling $slot" || exit $?
touch %s || exit $?
exit 0`, effectShellQuote(git), effectShellQuote(step), effectShellQuote(filepath.Join(siblings, "sibling-2")),
		effectShellQuote(siblings), effectShellQuote(git), effectShellQuote(ws.ManagedIdentity.BaseCommit),
		effectShellQuote(git), effectShellQuote(git), effectShellQuote(step))
	receipt := effectCensusShim(t, ws, `*" cat-file --batch-all-objects "*`, action)
	engine := &flatProbeEngine{run: func(w *Workspace, _ int) (gate.StageOutput, error) {
		refs := baselineGit(t, w.RootDir, "for-each-ref", "--format=%(objectname)", "refs/heads/weft/lease/sibling-*")
		record, err := managedWorkspaceIdentity(w, ProvisionOptsFromLease(effectLease(w)).Lease)
		if err != nil {
			t.Fatal(err)
		}
		manifest, err := readEffectManifest(record)
		if err != nil {
			t.Fatal(err)
		}
		ids := strings.Fields(refs)
		if len(ids) != 2 || !effectIDSet(manifest.Baseline)[ids[0]] || !effectIDSet(manifest.Baseline)[ids[1]] {
			t.Errorf("admission census did not include both checked sibling tips: %q", refs)
		}
		return gate.StageOutput{}, nil
	}}
	err = runCensusFixture(t.Context(), ws, engine)
	for _, slot := range []string{"sibling-1", "sibling-2"} {
		if tip := baselineGit(t, filepath.Join(siblings, slot), "rev-parse", "HEAD"); tip == ws.ManagedIdentity.BaseCommit {
			t.Fatalf("%s did not commit (observation: %v)", slot, err)
		}
	}
	if err != nil || engine.calls != 1 {
		var unavailable *ExternalEffectCheckError
		if errors.As(err, &unavailable) && unavailable.Evidence.Reason == "baseline_unreadable" &&
			errors.Is(err, errEffectStoreChanged) && engine.calls == 0 {
			t.Fatalf("sibling publication exhausted admission: %v (cause: %v)", err, unavailable.Err)
		}
		t.Fatalf("sibling publication produced an unexpected outcome: calls=%d err=%v", engine.calls, err)
	}
	data, err := os.ReadFile(receipt)
	if err != nil || strings.Count(string(data), "entered") != 4 {
		t.Fatalf("expected three admission inventories and one postcheck: %q %v", data, err)
	}
}

func TestExternalEffectCensusAdmitsIdenticalLooseRefresh(t *testing.T) {
	_, ws := resultFixture(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	witness := filepath.Join(scratch, "object")
	baselineWrite(t, witness, []byte("identical loose refresh"), 0600)
	oid := baselineGit(t, ws.RootDir, "hash-object", "-w", witness)
	loose := filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, "objects", oid[:2], oid[2:])
	oldTime := time.Date(2020, time.January, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(loose, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(loose)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(loose)
	if err != nil {
		t.Fatal(err)
	}
	entered := filepath.Join(scratch, "engine-entered")
	writes := filepath.Join(scratch, "refreshes")
	// Reflog runs after the store's bytes have been verified and before its
	// closing fence. Refresh once on every admission attempt, so a full retry
	// on its own cannot succeed. Set whole-second times of our choosing after
	// Git's write so the two refreshes cannot collapse into one filesystem tick.
	action := fmt.Sprintf(`
%s "$@" || exit $?
[ ! -e %s ] || exit 0
test "$(%s hash-object -w %s)" = %s || exit 1
if [ -e %s ]; then stamp=203001020000; else stamp=203001010000; fi
TZ=UTC0 touch -m -t "$stamp" %s || exit $?
printf '%%s\n' "$stamp" >> %s || exit $?
exit 0`, effectShellQuote(git), effectShellQuote(entered), effectShellQuote(git), effectShellQuote(witness),
		effectShellQuote(oid), effectShellQuote(writes), effectShellQuote(loose), effectShellQuote(writes))
	effectCensusShim(t, ws, `*" reflog show "*`, action)
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		baselineWrite(t, entered, nil, 0600)
		return gate.StageOutput{}, nil
	}}
	err = runCensusFixture(t.Context(), ws, engine)
	after, statErr := os.Stat(loose)
	contents, readErr := os.ReadFile(loose)
	history, historyErr := os.ReadFile(writes)
	first := time.Date(2030, time.January, 1, 0, 0, 0, 0, time.UTC)
	last := first
	if string(history) == "203001010000\n203001020000\n" {
		last = first.AddDate(0, 0, 1)
	}
	sameChangeTime, changeTimeErr := sameEffectChangeTime(old, after)
	if statErr != nil || readErr != nil || historyErr != nil || !os.SameFile(old, after) ||
		old.Mode() != after.Mode() || old.Size() != after.Size() || !bytes.Equal(before, contents) ||
		!after.ModTime().Equal(last) || changeTimeErr != nil || sameChangeTime {
		t.Fatalf("fixture did not refresh the same loose inode without changing its bytes: history=%q stat=%v read=%v history_err=%v",
			history, statErr, readErr, historyErr)
	}
	if err != nil || engine.calls != 1 {
		var unavailable *ExternalEffectCheckError
		if errors.As(err, &unavailable) && unavailable.Evidence.Reason == "baseline_unreadable" &&
			errors.Is(err, errEffectStoreChanged) && engine.calls == 0 && last.After(first) {
			t.Fatalf("identical loose refresh exhausted admission: %v", err)
		}
		t.Fatalf("unexpected identical loose refresh outcome: calls=%d refreshes=%q err=%v", engine.calls, history, err)
	}
	if string(history) != "203001010000\n" {
		t.Fatalf("identical loose refresh used a full admission retry: %q", history)
	}
}

func TestExternalEffectCensusManyLooseObjects(t *testing.T) {
	_, ws := resultFixture(t)
	const count = 12000
	setup := time.Now()
	seedEffectCensusLooseObjects(t, ws, count)
	t.Logf("loose fixture setup_count=%d setup=%s", count, time.Since(setup))
	receipt := effectCensusShim(t, ws, "*"+effectShellQuote(" fsck --full --strict ")+"*", ":")
	start := time.Now()
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		t.Logf("admission with %d detached loose objects took %s (%s)", count, time.Since(start), baselineGit(t, "", "--version"))
		return gate.StageOutput{}, nil
	}}
	if err := runCensusFixture(t.Context(), ws, engine); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(receipt); !os.IsNotExist(err) {
		t.Fatalf("large loose census invoked full fsck: %v", err)
	}
	if os.Getenv("WEFT_LANE_CENSUS_TIMING") == "1" {
		logEffectCensusTiming(t, ws)
	}
}

// Git loose objects are a zlib stream of the canonical hash input. Use one
// writer and one store handle for the fixture so it measures observation
// instead of timing 12,000 unrelated Git writes and input-file copies.
func seedEffectCensusLooseObjects(t *testing.T, ws *Workspace, count int) {
	t.Helper()
	objects, err := os.OpenRoot(filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, "objects"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = objects.Close() }()
	format := baselineGit(t, ws.RootDir, "rev-parse", "--show-object-format")
	hash := effectObjectHash(format)
	var compressed bytes.Buffer
	zipped, err := zlib.NewWriterLevel(&compressed, zlib.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	fanouts := make(map[string]bool)
	for i := range count {
		body := fmt.Sprintf("detached fixture %d\n", i)
		raw := fmt.Appendf(nil, "blob %d\x00%s", len(body), body)
		hash.Reset()
		_, _ = hash.Write(raw)
		oid := hex.EncodeToString(hash.Sum(nil))
		prefix := oid[:2]
		if !fanouts[prefix] {
			if err := objects.MkdirAll(prefix, 0700); err != nil {
				t.Fatal(err)
			}
			fanouts[prefix] = true
		}
		compressed.Reset()
		zipped.Reset(&compressed)
		if _, err := zipped.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err := zipped.Close(); err != nil {
			t.Fatal(err)
		}
		if err := objects.WriteFile(filepath.Join(prefix, oid[2:]), compressed.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExternalEffectCensusBatchesGitReads(t *testing.T) {
	_, ws := resultFixture(t)
	receipt := effectCensusShim(t, ws, `*" --no-replace-objects rev-parse "*|*" core.multiPackIndex=false rev-parse "*`, ":")
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		data, err := os.ReadFile(receipt)
		if err != nil {
			t.Fatal(err)
		}
		// Two identity reads and two own-ref reads bracket the observation.
		if calls := strings.Count(string(data), "entered\n"); calls != 4 {
			t.Errorf("precheck started %d Git revision reads, want 4", calls)
		}
		return gate.StageOutput{}, nil
	}}
	if err := runCensusFixture(t.Context(), ws, engine); err != nil || engine.calls != 1 {
		t.Fatalf("batched census did not enter engine: calls=%d err=%v", engine.calls, err)
	}
}

func logEffectCensusTiming(t *testing.T, ws *Workspace) {
	t.Helper()
	ctx := t.Context()
	snapshot, err := newEffectSnapshot(ctx, ws.RootDir, effectOptions(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.close()
	r := &effectGraphReader{snapshot: snapshot, expectedRoot: ws.RootDir, expectedCommon: ws.ManagedIdentity.RepositoryCommonDir}
	start := time.Now()
	_, format, err := r.identity(ctx, ws.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	identity := time.Since(start)
	start = time.Now()
	view, err := readEffectStoreView(ctx, r.objectDirs, 2*effectObjectHash(format).Size())
	if err != nil {
		t.Fatal(err)
	}
	viewTime := time.Since(start)
	start = time.Now()
	if _, _, err := r.verifyEffectStore(ctx, ws.RootDir, view, format); err != nil {
		t.Fatal(err)
	}
	verify := time.Since(start)
	start = time.Now()
	if _, err := r.readInventoryInput(ctx, ws.RootDir, nil, "cat-file", "--batch-all-objects", "--batch-check=%(objectname)"); err != nil {
		t.Fatal(err)
	}
	inventory := time.Since(start)
	start = time.Now()
	if _, err := r.verifyOwnedObjects(ctx, ws, format); err != nil {
		t.Fatal(err)
	}
	t.Logf("warm census phases: identity=%s store_view=%s verify_files=%s git_inventory=%s owned_objects=%s",
		identity, viewTime, verify, inventory, time.Since(start))
}

func TestExternalEffectCensusTargetDeadline(t *testing.T) {
	ws, remote, seed := effectPublicationFixture(t)
	receipt := effectCensusShim(t, ws, `*" rev-list --objects --no-object-names "*`, "exec sleep 60")
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) {
		baselineGit(t, remote, "update-ref", "refs/tags/timeout", seed)
		return gate.StageOutput{}, nil
	}}
	// Keep the production endpoint budget: a 2s EndpointTimeout also bounded
	// the baseline ref advertisement read and could expire there under host
	// load before the postcheck target_closure blocker was reached. The
	// postcheck sleep still exceeds the production deadline.
	err := runCensusFixture(t.Context(), ws, engine)
	if _, statErr := os.Stat(receipt); statErr != nil {
		t.Fatalf("target closure blocker not reached: %v", statErr)
	}
	var recovery *ExternalEffectRecoveryError
	if !errors.As(err, &recovery) || !errors.Is(err, context.DeadlineExceeded) ||
		recovery.Evidence.Reason != "attribution_unavailable" || recovery.Evidence.UnknownChanges != 1 ||
		!strings.Contains(err.Error(), "phase=postcheck read=target_closure deadline=") {
		t.Fatalf("target timeout lost recovery diagnosis: %v", err)
	}
}

func TestExternalEffectCensusReusesVerifiedLooseObjects(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Setenv("GIT_DEFAULT_HASH", format)
			ws := effectCensusBaseFixture(t)
			if err := os.Mkdir(filepath.Join(ws.RootDir, "nested"), 0700); err != nil {
				t.Fatal(err)
			}
			managedCommit(t, ws.RootDir, "nested/child")
			receipt := effectCensusShim(t, ws, "*"+effectShellQuote(" cat-file --batch ")+"*|*"+effectShellQuote(" ls-tree ")+"*", ":")
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
			if err := runCensusFixture(t.Context(), ws, engine); err != nil || engine.calls != 1 {
				t.Fatalf("verified loose checkout unavailable: calls=%d err=%v", engine.calls, err)
			}
			if _, err := os.Stat(receipt); !os.IsNotExist(err) {
				t.Fatalf("reopened already verified loose objects through Git: %v", err)
			}
		})
	}
}

func TestExternalEffectCensusFencesInPlaceObjectChange(t *testing.T) {
	_, ws := resultFixture(t)
	oid := effectCommitTree(t, ws.RootDir, baselineGit(t, ws.RootDir, "rev-parse", "HEAD^{tree}"), "detached census witness", ws.ManagedIdentity.BaseCommit)
	parent := filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, "objects", oid[:2])
	path := filepath.Join(parent, oid[2:])
	dir, err := os.Stat(parent)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helperLog := filepath.Join(t.TempDir(), "writer.log")
	receipt := effectCensusShim(t, ws, "*"+effectShellQuote(" reflog show ")+"*",
		fmt.Sprintf("%s \"$@\" || exit $?; WEFT_TEST_CENSUS_OVERWRITE=%s %s -test.run='^TestEffectCensusOverwriteHelper$' > %s 2>&1; exit $?",
			effectShellQuote(git), effectShellQuote(path), effectShellQuote(binary), effectShellQuote(helperLog)))
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
	err = runCensusFixture(t.Context(), ws, engine)
	if _, statErr := os.Stat(receipt); statErr != nil {
		t.Fatalf("in-place writer was not reached: %v", statErr)
	}
	afterFile, statErr := os.Stat(path)
	if statErr != nil || !os.SameFile(file, afterFile) {
		t.Fatalf("writer did not preserve the original inode: %v", statErr)
	}
	after, readErr := os.ReadFile(path)
	if readErr != nil || len(after) != len(before) || !bytes.HasPrefix(after, []byte("broken")) || bytes.Equal(before, after) ||
		afterFile.Mode() != file.Mode() || !afterFile.ModTime().Equal(file.ModTime()) {
		log, _ := os.ReadFile(helperLog)
		t.Fatalf("writer did not overwrite the inode while preserving its size, mode and mtime: %v\n%s", readErr, log)
	}
	afterDir, statErr := os.Stat(parent)
	if statErr != nil || !os.SameFile(dir, afterDir) || !dir.ModTime().Equal(afterDir.ModTime()) {
		t.Fatalf("writer changed the directory listing: %v", statErr)
	}
	sameChangeTime, changeTimeErr := sameEffectChangeTime(file, afterFile)
	if changeTimeErr != nil || sameChangeTime {
		t.Fatal("writer did not change the loose object's ctime")
	}
	var unavailable *ExternalEffectCheckError
	if !errors.As(err, &unavailable) || unavailable.Evidence.Reason != "baseline_unreadable" || engine.calls != 0 ||
		unavailable.Err.Error() != "invalid loose object compression" {
		t.Fatalf("in-place change escaped the store fence: engine_calls=%d outcome=%v", engine.calls, err)
	}
}

func TestEffectCensusOverwriteHelper(t *testing.T) {
	path := os.Getenv("WEFT_TEST_CENSUS_OVERWRITE")
	if path == "" {
		return
	}
	parent, name := filepath.Split(path)
	dir, err := os.OpenRoot(parent) //nolint:gosec // The parent test supplies a path in its disposable Git store.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dir.Close() }()
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("fixture object unavailable: %v", err)
	}
	if err := dir.Chmod(name, info.Mode().Perm()|0200); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := dir.Chmod(name, info.Mode().Perm()); err != nil {
			t.Error(err)
		}
	}()
	file, err := dir.OpenFile(name, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	}()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		t.Fatalf("writer opened a different fixture inode: %v", err)
	}
	if _, err := file.WriteAt([]byte("broken"), 0); err != nil {
		t.Fatal(err)
	}
	if err := file.Sync(); err != nil {
		t.Fatal(err)
	}
	// Keep size, mode and mtime stable so the observation must see the
	// change time of the original inode rather than a directory change.
	if err := dir.Chtimes(name, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
}

func TestExternalEffectCensusPackedAlternateFormats(t *testing.T) {
	for _, format := range []string{"sha1", "sha256"} {
		t.Run(format, func(t *testing.T) {
			t.Setenv("GIT_DEFAULT_HASH", format)
			ws := effectCensusBaseFixture(t)
			alternate := filepath.Join(t.TempDir(), "alternate store")
			baselineGit(t, "", "init", "-q", "--bare", "--object-format="+format, alternate)
			objects := filepath.Join(alternate, "objects")
			addDetachedCensusPack(t, ws, objects)
			alternates := filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, "objects", "info", "alternates")
			baselineWrite(t, alternates, []byte(objects+"\n"), 0600)
			engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, nil }}
			if err := runCensusFixture(t.Context(), ws, engine); err != nil || engine.calls != 1 {
				t.Fatalf("%s alternate store rejected at admission: %v", format, err)
			}
			t.Log(baselineGit(t, "", "--version"))
		})
	}
}
