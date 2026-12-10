//go:build unix

package processtest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/enrollmenttest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestEnrollmentSharedContracts(t *testing.T) {
	t.Run("inputs", testEnrollmentSharedInputs)
	t.Run("ordinary_child_inputs", testOrdinaryEnrollmentInputs)
	t.Run("wal_child_inputs", testWALEnrollmentInputs)
	t.Run("wrapper_outcome", testEnrollmentSharedOutcome)
	t.Run("decoder", func(t *testing.T) {
		raw := []byte(`{"version":1,"source_root":"fixture","issuer_id":"issuer","issuer_epoch":"epoch"}`)
		want := enrollmenttest.ResultFromOutput(t, "fixture", raw, nil, nil)
		if got := enrollmentResultFromOutput(t, "fixture", raw, nil, nil); got != want {
			t.Fatalf("shared_refused: decoder forwarding: %#v != %#v", got, want)
		}
		for kind, code := range map[string]string{"adhoc_enrollment_invalid_argument": "INVALID_PARAMS", "adhoc_enrollment_missing": "NOT_FOUND", "adhoc_enrollment_unavailable": "INTERNAL", "adhoc_enrollment_preparation_busy": "CONFLICT"} {
			diag, err := json.Marshal(map[string]any{"error": map[string]any{"code": code, "details": map[string]string{"error_kind": kind}}})
			if err != nil {
				t.Fatal(err)
			}
			enrollmentKind(t, nil, diag, errors.New("refused"), kind)
		}
	})
	t.Run("source_paths", func(t *testing.T) {
		root, err := cliartifact.AbsRepositoryPath(".")
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsAbs(root) {
			t.Fatal("shared_refused: root is relative")
		}
		for _, part := range []string{"internal/cli/adhoc_issuer_process_test.go", "internal/cli/processtest/adhoc_issuer_process_test.go"} {
			abs, err := cliartifact.AbsRepositoryPath(part)
			if err != nil {
				t.Fatal(err)
			}
			if abs != filepath.Join(root, filepath.FromSlash(part)) {
				t.Fatal("shared_refused: source path depends on package depth")
			}
			want, err := os.ReadFile(abs)
			if err != nil {
				t.Fatal(err)
			}
			got, err := readIssuerFixtureFile(abs)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(want, got) {
				t.Fatal("shared_refused: root-independent reader")
			}
		}
		missing := filepath.Join(t.TempDir(), "missing")
		_, err = readIssuerFixtureFile(missing)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("shared_refused: reader error/cause lost: %v", err)
		}
	})
	t.Run("source_contracts", testEnrollmentSharedSources)
	t.Run("wal_nil_changes", testEnrollmentWALNilChanges)
	t.Run("recipe_anchor_mismatch", testEnrollmentRecipeAnchorMismatch)
	t.Run("mixed_acquisition", testEnrollmentMixedAcquisition)
}

func testEnrollmentMixedAcquisition(t *testing.T) {
	type fixture struct {
		name  string
		build func(*testing.T) string
	}
	recipes := []fixture{{"ordinary", buildEnrollmentOverlay}, {"wal", buildEnrollmentWALOverlay}}
	var paths [2][2]string
	t.Run("acquire", func(t *testing.T) {
		for i, recipe := range recipes {
			for j := range paths[i] {
				t.Run(recipe.name+"_"+strconv.Itoa(j), func(t *testing.T) {
					t.Parallel()
					path := recipe.build(t)
					paths[i][j] = cliartifact.RequiredCLIOverride(t, path)
				})
			}
		}
	})
	for i, pair := range paths {
		if pair[0] == "" || pair[0] != pair[1] {
			t.Errorf("%s did not reuse the verified output: %q", recipes[i].name, pair)
		}
	}
	if paths[0][0] == paths[1][0] {
		t.Error("ordinary and WAL acquisitions returned the same driver")
	}
}

func testWALEnrollmentInputs(t *testing.T) {
	base := enrollmenttest.CaptureInputs()
	stale := "pending"
	base = base.WithEnv("GO_WEFT_ENROLL_RACE_ROLE", &stale)
	fault := enrollmenttest.WALFault{
		Protocol: enrollmenttest.WALBootstrap, Mode: enrollmenttest.WALDispatchRecovery,
		Role: enrollmenttest.WALDispatch, Dispatch: enrollmenttest.DispatchQualified,
	}
	selected, err := enrollmenttest.EncodeWALFault(base, fault, true)
	if err != nil {
		t.Fatal(err)
	}
	if selected.Getenv("GO_WEFT_ENROLL_SCENARIO") != string(fault.Protocol) ||
		selected.Getenv("GO_WEFT_ENROLL_LAUNCH_PARENT_PID") != strconv.Itoa(os.Getpid()) ||
		selected.Getenv("GO_WEFT_BOOT_MODE") != string(fault.Mode) ||
		selected.Getenv("GO_WEFT_BOOT_ROLE") != string(fault.Role) ||
		selected.Getenv("GO_WEFT_DISPATCH_QUALIFIED") != "1" ||
		selected.Getenv("GO_WEFT_ENROLL_RACE_ROLE") != "" ||
		base.Getenv("GO_WEFT_ENROLL_RACE_ROLE") != stale {
		t.Fatal("WAL selection did not isolate its launch inputs")
	}
	clear, err := enrollmenttest.EncodeWALFault(selected, enrollmenttest.WALFault{}, false)
	if err != nil || clear.Getenv("GO_WEFT_ENROLL_SCENARIO") != "" || clear.Getenv("GO_WEFT_DISPATCH_QUALIFIED") != "" {
		t.Fatalf("WAL zero selection retained an override: %v", err)
	}
	if _, err := enrollmenttest.EncodeWALFault(base, fault, false); err == nil {
		t.Fatal("WAL selection accepted absent pipes")
	}
	fault.Role = enrollmenttest.WALReader
	if _, err := enrollmenttest.EncodeWALFault(base, fault, true); err == nil {
		t.Fatal("WAL selection accepted a dispatch fault for a reader")
	}
}

func testOrdinaryEnrollmentInputs(t *testing.T) {
	base := enrollmenttest.CaptureInputs()
	for key, value := range map[string]string{
		"GO_WEFT_ENROLL_SCENARIO":          "foreign_witness",
		"GO_WEFT_ENROLL_LAUNCH_PARENT_PID": "1",
		"GO_WEFT_ENROLL_FAULT":             "finalized",
		"GO_WEFT_ENROLL_FAULT_SECOND":      "1",
		"GO_WEFT_ENROLL_DSN_TRACE":         "/stale-trace",
		"KEEP":                             "fixture",
	} {
		base = base.WithEnv(key, &value)
	}
	snapshot := base.Environ()
	fault := enrollmenttest.OrdinaryFault{
		Scenario: enrollmenttest.ContinuityCrash, Durability: enrollmenttest.Enrolling,
		Occurrence: enrollmenttest.First,
	}
	selected, err := enrollmenttest.EncodeOrdinaryFault(base, fault)
	if err != nil {
		t.Fatal(err)
	}
	if selected.Getenv("GO_WEFT_ENROLL_SCENARIO") != string(fault.Scenario) ||
		selected.Getenv("GO_WEFT_ENROLL_LAUNCH_PARENT_PID") != strconv.Itoa(os.Getpid()) ||
		selected.Getenv("GO_WEFT_ENROLL_FAULT") != string(fault.Durability) ||
		selected.Getenv("GO_WEFT_ENROLL_FAULT_SECOND") != "" ||
		selected.Getenv("GO_WEFT_ENROLL_DSN_TRACE") != "" {
		t.Fatal("typed selection retained an inherited value")
	}
	unselected, err := enrollmenttest.EncodeOrdinaryFault(selected, enrollmenttest.OrdinaryFault{})
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"GO_WEFT_ENROLL_SCENARIO", "GO_WEFT_ENROLL_LAUNCH_PARENT_PID", "GO_WEFT_ENROLL_FAULT"} {
		if unselected.Getenv(key) != "" {
			t.Fatalf("zero selection retained %s", key)
		}
	}
	selected.Environment[0] = "CHANGED=child"
	if unselected.Getenv("KEEP") != "fixture" || !reflect.DeepEqual(base.Environ(), snapshot) {
		t.Fatal("child selections share their input snapshots")
	}
	for _, invalid := range []enrollmenttest.OrdinaryFault{
		{Scenario: "unknown"},
		{Scenario: enrollmenttest.ContinuityCrash, Durability: enrollmenttest.Prepared, Occurrence: enrollmenttest.First},
		{Scenario: enrollmenttest.KeyCrash, Key: "unknown"},
		{Scenario: enrollmenttest.InitializeCrash},
		{Scenario: enrollmenttest.RotationHold, Path: "relative"},
		{Scenario: enrollmenttest.ForeignWitness, Occurrence: enrollmenttest.Second},
		{Scenario: enrollmenttest.ReadOnly, Path: t.TempDir(), SQL: "unknown"},
		{Path: t.TempDir()},
	} {
		if _, err := enrollmenttest.EncodeOrdinaryFault(base, invalid); err == nil {
			t.Fatalf("accepted invalid fault %+v", invalid)
		}
	}
}

func testEnrollmentSharedInputs(t *testing.T) {
	base := fixtureInputs{runtimepath.Inputs{Environment: []string{"KEEP=original", "CHANGE=old"}, Home: "old-home", HomeErr: errors.New("old home error")}}
	snapshot := base.Environ()
	clone := base.Clone()
	clone.Environment[0] = "KEEP=clone"
	if !reflect.DeepEqual(base.Environ(), snapshot) {
		t.Fatal("shared_refused: clone aliases inputs")
	}
	env := base.Environ()
	env[0] = "KEEP=external"
	if !reflect.DeepEqual(base.Environ(), snapshot) {
		t.Fatal("shared_refused: Environ aliases inputs")
	}
	value := "new"
	got := base.WithEnv("CHANGE", &value)
	if got.Getenv("CHANGE") != "new" || got.Getenv("KEEP") != "original" || base.Getenv("CHANGE") != "old" {
		t.Fatal("shared_refused: override isolation")
	}
	if got.WithEnv("CHANGE", nil).Getenv("CHANGE") != "" {
		t.Fatal("shared_refused: remove override")
	}
	for _, row := range []struct{ key, value string }{{"HOME", "new-home"}, {"TMPDIR", "new-temp"}, {runtimepath.Env, "new-runtime"}, {runtimepath.AuthorityEnv, "new-authority"}} {
		actual := fixtureEnvironment(base, row.key, row.value)
		expected := enrollmenttest.WithEnvironment(enrollmenttest.Inputs{Inputs: base.Inputs}, row.key, row.value)
		if !reflect.DeepEqual(actual.Inputs, expected.Inputs) || !reflect.DeepEqual(base.Environ(), snapshot) {
			t.Fatalf("shared_refused: field forwarding %s", row.key)
		}
		if row.key == "HOME" && (actual.Home != "new-home" || actual.HomeErr != nil) {
			t.Fatal("shared_refused: HOME field/error override")
		}
	}
	// Fixture construction only allocates private directories; it opens no store.
	f := newEnrollmentFixtureExplicit(t, base)
	other := f
	f.setenv("KEEP", "fixture")
	if other.inputs.Getenv("KEEP") != "original" || base.Getenv("KEEP") != "original" {
		t.Fatal("shared_refused: fixture mutates caller")
	}
	shared := f.shared()
	if shared.Root != f.root || !reflect.DeepEqual(shared.Inputs.Inputs, f.inputs.Inputs) {
		t.Fatal("shared_refused: fixture parameters")
	}
}

func testEnrollmentSharedOutcome(t *testing.T) {
	success := []byte(`{"version":1,"source_root":"fixture","issuer_id":"issuer","issuer_epoch":"epoch"}`)
	busy := []byte(`{"error":{"details":{"error_kind":"adhoc_enrollment_preparation_busy"}}}`)
	rows := [][]enrollmentConcurrentResult{
		{{out: success}, {out: success}},
		{{out: success}, {diag: busy, err: errors.New("busy")}},
		{{out: success}, {diag: busy, cause: []byte("admission identity not found"), err: errors.New("busy")}},
		{{out: success}, {diag: busy, cause: []byte("sqlite: 261"), err: errors.New("busy")}},
		{{out: success}, {out: []byte(`{"issuer_id":"other","issuer_epoch":"epoch"}`)}},
		{{diag: busy, err: errors.New("busy")}, {diag: busy, err: errors.New("busy")}},
	}
	for i, row := range rows {
		shared := make([]enrollmenttest.ConcurrentResult, len(row))
		for j, r := range row {
			shared[j] = enrollmenttest.ConcurrentResult{Out: r.out, Diag: r.diag, Cause: r.cause, Err: r.err}
		}
		want, we := enrollmenttest.CheckConcurrentOutcome(shared)
		got, ge := checkConcurrentEnrollmentOutcome(row)
		if got != want || (ge == nil) != (we == nil) || ge != nil && ge.Error() != we.Error() {
			t.Fatalf("shared_refused: outcome forwarding %d: %#v %v != %#v %v", i, got, ge, want, we)
		}
	}
	if _, err := checkConcurrentEnrollmentOutcome(rows[2]); err == nil {
		t.Fatal("shared_refused: forbidden cause accepted")
	}
	if _, err := checkConcurrentEnrollmentOutcome(rows[3]); err == nil {
		t.Fatal("shared_refused: forbidden recovery cause accepted")
	}
}
