package sqliteguard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type Plan struct {
	ID                string                          `json:"id"`
	SourceFingerprint string                          `json:"source_fingerprint"`
	MappingDigest     string                          `json:"mapping_digest"`
	ProviderNamespace string                          `json:"provider_namespace"`
	RepoRoot          string                          `json:"repo_root"`
	Mappings          []Mapping                       `json:"mappings"`
	Maintenance       *daemonproto.MaintenanceRequest `json:"maintenance,omitempty"`
}
type Mapping struct {
	SourceIdentity    string `json:"source_identity"`
	SourceRoot        string `json:"source_root"`
	ProviderNamespace string `json:"provider_namespace"`
	RepoRoot          string `json:"repo_root"`
}
type State struct {
	Phase string
	Epoch int64
	Plan  Plan
}

// Record retains source bytes, including full event payloads.
// Intent records use the original pause identity as SourceID, preserving its map.
type Record struct {
	Kind, SourceIdentity, SourceID, DecisionID string
	Ordinal                                    int64
	Original                                   json.RawMessage
}
type Receipt struct {
	StepID, Kind, TargetID, CommandDigest string
	Original                              json.RawMessage
}

var ErrConflict = errors.New("owner migration evidence conflict")

type Config struct {
	// Coverage and Quiescence belong to the complete native profile. They are
	// deliberately absent on legacy metadata-only fixtures, not optional on the
	// owner-installed administrative profiles.
	Coverage   *CoverageDeclaration
	Quiescence func(string, daemonproto.MaintenanceRequest) error
	// Preflight validates the closed owner profile without accessing storage.
	// Nil means the composition profile is incomplete, not an older fallback.
	Preflight func(string, daemonproto.MaintenanceRequest) error
	// SourcePath is supplied by the storage owner for an independent query-only
	// export while its normal connection is reserved. It is never a wire selector.
	SourcePath                 string
	Control, Records, Receipts string
	Verify                     func(context.Context, *sql.Conn, Plan) error
	VerifyReceipt              func(Receipt) error
	// CurrentSources hashes the complete owner-defined source scopes on the
	// reserved writer, excluding only transport/checkpoint bookkeeping.
	CurrentSources func(context.Context, *sql.Conn, Plan) ([]daemonproto.MaintenanceSource, error)
	// Stage and Operate are installed only by a native owner. They decode closed
	// owner payloads and use its existing typed mutation/permit on this writer;
	// no caller can supply SQL or a callback over the administrative channel.
	Stage   func(context.Context, *sql.Conn, State, daemonproto.MaintenanceRequest) error
	Operate func(context.Context, *sql.Conn, State, string, daemonproto.MaintenanceRequest, []daemonproto.MaintenanceCheckpoint) (daemonproto.MaintenanceResult, error)
}
type Owner struct {
	db     *sql.DB
	config Config
}

func NewOwner(db *sql.DB, c Config) *Owner {
	if c.Coverage != nil {
		copy := *c.Coverage
		copy.Required = append([]string(nil), copy.Required...)
		copy.Guarded = append([]string(nil), copy.Guarded...)
		c.Coverage = &copy
	}
	return &Owner{db: db, config: c}
}
func MappingDigest(m []Mapping) (string, error) {
	raw, err := json.Marshal(struct {
		Mappings []Mapping `json:"mappings"`
	}{m})
	if err != nil {
		return "", err
	}
	return daemonproto.DispatchRequestDigest(raw)
}

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func (o *Owner) read(ctx context.Context, q rowQuery) (s State, err error) {
	if !identifier(o.config.Control) || (o.config.Records != "" && !identifier(o.config.Records)) || (o.config.Receipts != "" && !identifier(o.config.Receipts)) {
		return s, ErrConflict
	}
	var raw []byte
	var permit int
	var id, fingerprint, digest, namespace, root string
	err = q.QueryRowContext(OwnerReadContext(ctx), `SELECT phase,epoch,plan,permit_active,migration_id,source_fingerprint,mapping_digest,provider_namespace,repo_root FROM `+o.config.Control+` WHERE singleton=1`).Scan(&s.Phase, &s.Epoch, &raw, &permit, &id, &fingerprint, &digest, &namespace, &root)
	if err != nil {
		return s, err
	}
	if permit != 0 {
		return s, &MaintenanceError{Reason: "permit_not_cleared"}
	}
	if err = jsonstrict.Decode(raw, &s.Plan); err != nil {
		return s, err
	}
	if id != s.Plan.ID || fingerprint != s.Plan.SourceFingerprint || digest != s.Plan.MappingDigest || namespace != s.Plan.ProviderNamespace || root != s.Plan.RepoRoot {
		return s, ErrConflict
	}
	if s.Phase == "legacy" {
		// Match LegacyPredicate's empty-object rule, not merely Go zero values.
		// A null or explicitly zero-valued plan is inconsistent owner evidence.
		var object map[string]json.RawMessage
		if e := json.Unmarshal(raw, &object); e != nil || object == nil || len(object) != 0 || s.Epoch != 0 || !reflect.DeepEqual(s.Plan, Plan{}) {
			return s, ErrConflict
		}
	}
	return s, nil
}
func (o *Owner) StateOn(ctx context.Context, q rowQuery) (State, error) { return o.read(ctx, q) }
func (o *Owner) State(ctx context.Context) (State, error)               { return o.read(ctx, o.db) }
func (o *Owner) write(ctx context.Context, fn func(*sql.Conn) error) (err error) {
	ctx = OwnerReadContext(ctx)
	c, err := o.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if _, err = c.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	defer func() { _, _ = c.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`) }()
	if err = fn(c); err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `COMMIT`)
	return err
}
func (o *Owner) Begin(ctx context.Context, p Plan) (out *Session, err error) {
	ctx = OwnerReadContext(ctx)
	err = o.write(ctx, func(c *sql.Conn) error {
		var e error
		out, e = o.beginOn(ctx, c, p)
		return e
	})
	return out, err
}

func (o *Owner) beginOn(ctx context.Context, c *sql.Conn, p Plan) (*Session, error) {
	digest, e := MappingDigest(p.Mappings)
	if e != nil {
		return nil, e
	}
	if !daemonproto.ValidLifecycleID(p.ID) || !daemonproto.ValidLifecycleDigest(p.SourceFingerprint) || !daemonproto.ValidLifecycleID(p.ProviderNamespace) || !filepath.IsAbs(p.RepoRoot) || filepath.Clean(p.RepoRoot) != p.RepoRoot || p.MappingDigest != digest || len(p.Mappings) == 0 {
		return nil, ErrConflict
	}
	seen := map[string]bool{}
	for _, m := range p.Mappings {
		if !daemonproto.ValidLifecycleID(m.SourceIdentity) || !filepath.IsAbs(m.SourceRoot) || filepath.Clean(m.SourceRoot) != m.SourceRoot || m.ProviderNamespace != p.ProviderNamespace || m.RepoRoot != p.RepoRoot || seen[m.SourceIdentity] {
			return nil, ErrConflict
		}
		seen[m.SourceIdentity] = true
	}
	if o.config.Verify != nil {
		if e = o.config.Verify(ctx, c, p); e != nil {
			return nil, e
		}
	}
	s, e := o.read(ctx, c)
	if e != nil {
		return nil, e
	}
	if s.Phase != "legacy" {
		if reflect.DeepEqual(s.Plan, p) && s.Phase != "active" && s.Phase != "retired" {
			return &Session{o, s.Plan, s.Epoch}, nil
		}
		return nil, ErrConflict
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return nil, e
	}
	if _, e = c.ExecContext(ctx, `UPDATE `+o.config.Control+` SET phase='maintenance',epoch=epoch+1,migration_id=?,source_fingerprint=?,mapping_digest=?,provider_namespace=?,repo_root=?,plan=? WHERE singleton=1`, p.ID, p.SourceFingerprint, p.MappingDigest, p.ProviderNamespace, p.RepoRoot, raw); e != nil {
		return nil, e
	}
	var frozen Plan
	if e = jsonstrict.Decode(raw, &frozen); e != nil {
		return nil, e
	}
	return &Session{o, frozen, s.Epoch + 1}, nil
}

// Session cannot be constructed outside the owner; every operation validates
// its immutable plan, current epoch and metadata-only operation scope again.
type Session struct {
	owner *Owner
	plan  Plan
	epoch int64
}

func (p *Session) with(ctx context.Context, fn func(*sql.Conn, State) error) error {
	return p.withCurrent(ctx, func(c *sql.Conn, s State, _ []daemonproto.MaintenanceCheckpoint) error { return fn(c, s) })
}
func (p *Session) withCurrent(ctx context.Context, fn func(*sql.Conn, State, []daemonproto.MaintenanceCheckpoint) error) error {
	ctx = OwnerReadContext(ctx)
	return p.owner.write(ctx, func(c *sql.Conn) error {
		s, e := p.owner.read(ctx, c)
		if e != nil {
			return e
		}
		if s.Epoch != p.epoch || !reflect.DeepEqual(s.Plan, p.plan) || (s.Phase != "maintenance" && s.Phase != "staging" && s.Phase != "ready") {
			return ErrConflict
		}
		if p.owner.config.Verify != nil {
			if e = p.owner.config.Verify(ctx, c, p.plan); e != nil {
				return e
			}
		}
		heads := []daemonproto.MaintenanceCheckpoint{}
		if s.Plan.Maintenance != nil {
			heads, e = p.owner.sessionHeads(ctx, c, s)
			if e != nil {
				return e
			}
		}
		return fn(c, s, heads)
	})
}
func (p *Session) State(ctx context.Context) (out State, err error) {
	err = p.with(ctx, func(_ *sql.Conn, s State) error { out = s; return nil })
	return out, err
}
func (p *Session) Advance(ctx context.Context, phase string) error {
	// Transport sessions advance only through their retained operation and checkpoint path.
	if p.plan.Maintenance != nil {
		return ErrConflict
	}
	return p.with(ctx, func(c *sql.Conn, s State) error {
		allowed := (s.Phase == "maintenance" && phase == "staging") || (s.Phase == "staging" && phase == "ready") || s.Phase == phase
		if !allowed {
			return ErrConflict
		}
		_, err := c.ExecContext(ctx, `UPDATE `+p.owner.config.Control+` SET phase=? WHERE singleton=1 AND epoch=?`, phase, p.epoch)
		return err
	})
}
func (p *Session) hasSource(id string) bool {
	for _, m := range p.plan.Mappings {
		if m.SourceIdentity == id {
			return true
		}
	}
	return false
}
func (p *Session) Record(ctx context.Context, r Record) error {
	// Transport sessions advance only through their retained operation and checkpoint path.
	if p.plan.Maintenance != nil {
		return ErrConflict
	}
	if p.owner.config.Records == "" || (r.Kind != "escalation" && r.Kind != "intent") || !p.hasSource(r.SourceIdentity) || r.SourceID == "" || r.DecisionID == "" || r.Ordinal < 0 || !json.Valid(r.Original) {
		return ErrConflict
	}
	return p.with(ctx, func(c *sql.Conn, _ State) error {
		old := Record{Kind: r.Kind, SourceIdentity: r.SourceIdentity, SourceID: r.SourceID}
		e := c.QueryRowContext(OwnerReadContext(ctx), `SELECT decision_id,source_ordinal,original FROM `+p.owner.config.Records+` WHERE migration_id=? AND source_identity=? AND source_kind=? AND source_id=?`, p.plan.ID, r.SourceIdentity, r.Kind, r.SourceID).Scan(&old.DecisionID, &old.Ordinal, &old.Original)
		if e == nil {
			if reflect.DeepEqual(old, r) {
				return nil
			}
			return ErrConflict
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		_, e = c.ExecContext(ctx, `INSERT INTO `+p.owner.config.Records+`(migration_id,source_identity,source_kind,source_id,decision_id,source_ordinal,original) VALUES(?,?,?,?,?,?,?)`, p.plan.ID, r.SourceIdentity, r.Kind, r.SourceID, r.DecisionID, r.Ordinal, []byte(r.Original))
		return e
	})
}
func (p *Session) Receipt(ctx context.Context, r Receipt) error {
	// Transport sessions advance only through their retained operation and checkpoint path.
	if p.plan.Maintenance != nil {
		return ErrConflict
	}
	if strings.HasPrefix(r.StepID, "maintenance:") {
		return ErrConflict
	}
	if (r.Kind != "inventory" && r.Kind != "import" && r.Kind != "verify") || r.StepID == "" || (!p.hasSource(r.TargetID) && r.TargetID != p.plan.ID) || !daemonproto.ValidLifecycleDigest(r.CommandDigest) || !json.Valid(r.Original) {
		return ErrConflict
	}
	if p.owner.config.VerifyReceipt != nil {
		if err := p.owner.config.VerifyReceipt(r); err != nil {
			return err
		}
	}
	return p.with(ctx, func(c *sql.Conn, _ State) error {
		old := Receipt{StepID: r.StepID}
		e := c.QueryRowContext(OwnerReadContext(ctx), `SELECT kind,target_id,command_digest,original FROM `+p.owner.config.Receipts+` WHERE migration_id=? AND step_id=?`, p.plan.ID, r.StepID).Scan(&old.Kind, &old.TargetID, &old.CommandDigest, &old.Original)
		if e == nil {
			if reflect.DeepEqual(old, r) {
				return nil
			}
			return ErrConflict
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		_, e = c.ExecContext(ctx, `INSERT INTO `+p.owner.config.Receipts+`(migration_id,step_id,epoch,kind,target_id,command_digest,original) VALUES(?,?,?,?,?,?,?)`, p.plan.ID, r.StepID, p.epoch, r.Kind, r.TargetID, r.CommandDigest, []byte(r.Original))
		return e
	})
}
