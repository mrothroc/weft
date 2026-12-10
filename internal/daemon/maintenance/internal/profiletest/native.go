package profiletest

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensus"
	"wefthq.dev/weft/internal/daemon/maintenance/internal/projectcensustest"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// The test entry points supply the producer before any fixture can run.
var openFixtureAdmission func(string) *admissionstore.Store

type M0NativeFixture struct {
	Path, Root string
	FullHost   bool
	Cfg        adhoclease.Config
	Store      *adhoclease.Store
	Owner      *escalation.M0NativeOwner
	Request    public.MaintenanceRequest
	Active     *escalation.M0Observation
	Identity   string
}

type M0FixtureShape struct {
	Name                                            string
	Legacy, Empty, Long, Operator, Boundary, Absent bool
	Transitions, Whitespace                         int
	Rows                                            int
}

func NewM0NativeFixture(t *testing.T) *M0NativeFixture {
	return NewM0NativeFixtureShape(t, M0FixtureShape{Name: "fresh"})
}
func NewM0NativeFixtureShape(t *testing.T, shape M0FixtureShape) *M0NativeFixture {
	t.Helper()
	return newNativeFixtureIn(t, newFixtureRoot(t), shape)
}

func newFixtureRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func newNativeFixtureIn(t *testing.T, root string, shape M0FixtureShape) *M0NativeFixture {
	t.Helper()
	var err error
	f := &M0NativeFixture{Root: root, Path: filepath.Join(root, "daemon.db")}
	home := filepath.Join(t.TempDir(), "home")
	if err = os.MkdirAll(filepath.Join(home, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	// Model an initialized project; leave plugins absent for the option-B path.
	if err = os.Mkdir(filepath.Join(f.Root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	history, err := escalation.NewStore(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = history.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "task", Question: "original", Options: []string{"yes", "no"}, Metadata: map[string]string{"original": "value"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < shape.Rows; i++ {
		if _, err = history.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: fmt.Sprintf("history-%d", i), Question: "original", Options: []string{"yes", "no"}}); err != nil {
			t.Fatal(err)
		}
	}
	if err = history.Close(); err != nil {
		t.Fatal(err)
	}
	if shape.Legacy {
		db, e := sql.Open("sqlite", f.Path)
		if e != nil {
			t.Fatal(e)
		}
		script, e := os.ReadFile(filepath.Join(M0FixtureRepository(t), "internal/testutil/adhoclegacy/journal.sql"))
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.ExecContext(t.Context(), string(script)); e != nil {
			t.Fatal(e)
		}
		if shape.Empty {
			if _, e = db.ExecContext(t.Context(), "DELETE FROM adhoc_operations;DELETE FROM adhoc_execution_drains;DELETE FROM adhoc_task_bindings;DELETE FROM adhoc_grants;DELETE FROM adhoc_run_epochs;DELETE FROM dispatch_admissions;"); e != nil {
				t.Fatal(e)
			}
		}
		if e = db.Close(); e != nil {
			t.Fatal(e)
		}
	}
	journal := openFixtureAdmission(f.Path)
	if _, _, err = journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "fixture", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"fixture"}`)}, func() string { return "fixture-run" }); err != nil {
		t.Fatal(err)
	}
	runtimeRoot := filepath.Join(root, "runtime")
	if shape.Long {
		runtimeRoot = filepath.Join(runtimeRoot, "organizations", "acme-engineering", "workspaces", "customer-platform", "services", "multi-region-processing", "retained-worktrees", "release-maintenance", "operator-state", "weft-runtime")
	}
	if shape.Operator {
		// Preserve the measured locator lengths independently of TempDir's
		// test-name prefix. Components remain within native pathname limits.
		target := 386
		if shape.Boundary {
			target = 914
		}
		runtimeRoot = filepath.Join(root, "operator-layout", "regional-operations", "production-automation")
		for len(runtimeRoot) < target {
			n := min(120, target-len(runtimeRoot)-1)
			if n < 1 {
				t.Fatal("runtime locator cannot fit measured boundary")
			}
			runtimeRoot = filepath.Join(runtimeRoot, strings.Repeat("r", n))
		}
		if len(runtimeRoot) != target {
			t.Fatal("measured runtime locator drift")
		}
	}

	if err = os.MkdirAll(runtimeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	layout, err := runtimepath.Resolve(runtimeRoot, "")
	if err != nil {
		t.Fatal(err)
	}
	authority, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.Cfg = adhoclease.Config{Path: f.Path, Layout: layout, IssuerDirectory: filepath.Join(authority, "issuer")}
	if !shape.Absent {
		f.Store, err = adhoclease.Open(t.Context(), f.Cfg)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if f.Owner != nil {
			if e := f.Owner.Close(); e != nil {
				t.Error(e)
			}
		}
		if f.Store != nil {
			if e := f.Store.Close(); e != nil {
				t.Error(e)
			}
		}
	})
	if shape.Transitions > 0 {
		record, _, e := journal.Resolve(t.Context(), admissionstore.Candidate{Scope: "host", Kind: "enqueue", Key: "history", Digest: "digest", Placement: "adhoc", FrozenRequest: []byte(`{"prompt":"history"}`)}, func() string { return "history-run" })
		if e != nil {
			t.Fatal(e)
		}
		admission, e := journal.Stamp(t.Context(), record, time.Now().UTC())
		if e != nil {
			t.Fatal(e)
		}
		source := filepath.Join(root, "source")
		if e = os.Mkdir(source, 0700); e != nil {
			t.Fatal(e)
		}
		for range shape.Transitions {
			grant, e := f.Store.Acquire(t.Context(), adhoclease.GrantRequest{Admission: admission, SourceRoot: source, TTL: time.Minute, Cadence: time.Second})
			if e != nil {
				t.Fatal(e)
			}
			if e = f.Store.Fence(t.Context(), grant); e != nil {
				t.Fatal(e)
			}
		}
		if e = f.Store.Close(); e != nil {
			t.Fatal(e)
		}
		f.Store, e = adhoclease.Open(t.Context(), f.Cfg)
		if e != nil {
			t.Fatal(e)
		}
	}
	if shape.Whitespace > 0 {
		file, e := os.OpenFile(filepath.Join(f.Cfg.IssuerDirectory, "witness.json"), os.O_WRONLY|os.O_APPEND, 0)
		if e != nil {
			t.Fatal(e)
		}
		_, e = file.Write(bytes.Repeat([]byte(" "), shape.Whitespace))
		e = errors.Join(e, file.Close())
		if e != nil {
			t.Fatal(e)
		}
	}
	f.Identity, err = sqliteguard.FileIdentity(f.Path)
	if err != nil {
		t.Fatal(err)
	}
	mappings := []sqliteguard.Mapping{{SourceIdentity: f.Identity, SourceRoot: root, ProviderNamespace: "provider", RepoRoot: root}}
	mappingDigest, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	plan := sqliteguard.Plan{ID: "native-plan", RepoRoot: root, ProviderNamespace: "provider", Mappings: mappings, MappingDigest: mappingDigest, SourceFingerprint: public.MaintenanceBytesDigest(nil)}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	payload := public.MaintenancePayload{Format: "native-maintenance-m0-plan-v2", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	f.Request = public.MaintenanceRequest{Version: 1, Session: public.MaintenanceSession{Target: public.MaintenanceTarget{OwnerID: "native-history", StoreID: f.Identity, Root: root}, Plan: public.MaintenancePlanRef{PlanID: plan.ID, ManifestDigest: public.MaintenanceBytesDigest(nil), Digest: payload.Digest}, SessionID: "native-session", Epoch: "0", PrincipalID: "operator"}, Payload: payload, Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{}, Prepare: true, Limit: 64}
	f.Owner, err = escalation.OpenM0Owner(t.Context(), f.Path, f.Request, f.Ports(t))
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func (f *M0NativeFixture) Ports(t *testing.T) escalation.M0NativePorts {
	return escalation.M0NativePorts{
		Admission: func(ctx context.Context, image string, _ sqliteguard.Plan) (escalation.M0Observation, error) {
			if image == "" {
				image = f.Path
			}
			capture, err := openFixtureAdmission(image).CaptureMaintenanceInventory(ctx, "admission:"+f.Identity)
			if err != nil {
				return escalation.M0Observation{}, err
			}
			schema, digest, total, clear := capture.Facts()
			pages := []public.MaintenancePayload{}
			for first := uint64(0); first < total || first == 0; first += 64 {
				page, e := capture.Page(first, 64)
				if e != nil {
					return escalation.M0Observation{}, e
				}
				pages = append(pages, page)
				if first+64 >= total {
					break
				}
			}
			return escalation.M0Observation{Source: public.MaintenanceSource{SourceID: "admission:" + f.Identity, SchemaDigest: schema, LogicalDigest: digest, PreconditionsClear: clear}, Pages: pages, Total: total}, nil
		},
		Adhoc: func(ctx context.Context, _ sqliteguard.Plan) (out escalation.M0Observation, err error) {
			if f.Active != nil {
				return *f.Active, nil
			}
			err = m0inventory.WithWitnessExport(ctx, f.Cfg, "", func(digest string, payload public.MaintenancePayload) error {
				rows, e := maintenance.DecodeSourceRows(payload)
				if e != nil {
					return e
				}
				out = escalation.M0Observation{Source: public.MaintenanceSource{SourceID: rows.SourceID, SchemaDigest: rows.SchemaDigest, LogicalDigest: digest, PreconditionsClear: true}, Pages: []public.MaintenancePayload{payload}, EvidenceDigest: digest, Total: 2}
				return nil
			})
			return out, err
		},
		Quiescence: func(method string, p public.MaintenanceRequest) error {
			ctx := t.Context()
			if method != public.MethodMaintenanceSessionBegin {
				return nil
			}
			if !sqliteguard.PreparedObservationMatches(ctx, f.Path) && f.Active == nil {
				return sqliteguard.ErrConflict
			}
			table, err := procidentity.CaptureIndependentTable(ctx)
			if err != nil {
				return fmt.Errorf("BLOCKED native process census: %w", err)
			}
			request := maintenance.ProjectCensusRequest{SourceIdentity: f.Identity, ProjectRoot: f.Root, Host: table.Host}
			for _, process := range table.Processes {
				if process.Process.PID == os.Getpid() {
					request.Coordinator = process
				}
			}
			request, err = m0inventory.ConfigureProjectCensus(ctx, request, filepath.Join(f.Root, "cache"))
			if err != nil {
				return err
			}
			if !f.FullHost {
				found := false
				for _, source := range p.Sources {
					if source.Identity == f.Identity {
						found = true
					}
				}
				if !found {
					return fmt.Errorf("prepared fixture source identity missing")
				}
				return CheckScopedProjectQuiescenceForTest(ctx, request, procidentity.CaptureIndependentTable, nil)
			}
			return maintenance.ProjectQuiescencePrecondition(ctx, request)(method, p)
		},
	}
}
func M0FixtureRepository(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("fixture repository location unavailable")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "../../../../.."))
}

func CheckScopedProjectQuiescenceForTest(ctx context.Context, r maintenance.ProjectCensusRequest, capture func(context.Context) (procidentity.IndependentTable, error), required []procidentity.NativeProcess) error {
	request := projectcensus.Adapt(projectcensus.RequestFields[maintenance.ExecutableIdentities, maintenance.ProjectLaunch](r))
	return projectcensustest.CheckScopedProjectQuiescenceForTest(ctx, request, capture, required)
}
