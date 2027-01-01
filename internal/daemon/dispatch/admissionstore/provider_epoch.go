package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strconv"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func providerControl(ctx context.Context, c journalTransaction, r Record) (Submission, preparation, error) {
	if err := current(ctx, c, r); err != nil {
		return Submission{}, preparation{}, err
	}
	v, err := loadSubmission(ctx, c, r)
	if err != nil {
		return v, preparation{}, err
	}
	if v.RefusalDigest != "" {
		return v, preparation{}, ErrRejected
	}
	if v.Provider == nil {
		return v, preparation{}, ErrLegacy
	}
	if v.Generation != r.ObservedRecoveryGeneration || v.RecoveryID != "" {
		return v, preparation{}, ErrRecovery
	}
	if v.Provider.Version != daemonproto.DispatchLifecycleVersion {
		return v, preparation{}, ErrConflict
	}
	b := v.Provider.Binding
	if b.Scope != r.Scope || b.AdmissionKey != r.Key || b.RunID != r.Run.RunID || b.ProviderAdmissionKey != r.ProviderAdmissionKey || b.SessionID != r.SessionRef || b.InputDigest != r.Digest {
		return v, preparation{}, ErrConflict
	}
	p, err := readPreparation(ctx, c, b.PreparationID)
	if err != nil {
		return v, p, err
	}
	if p.phase != "published" || p.run != r.Run.RunID || p.session != r.SessionRef || p.scope != r.Scope || p.key != r.Key || p.kind != r.Kind || p.input != r.Digest || p.task != b.TaskID || p.root != b.RepoRoot || p.namespace != v.Provider.Namespace || p.token == "" {
		return v, p, ErrConflict
	}
	authority, err := readAuthority(ctx, c)
	if err != nil {
		return v, p, err
	}
	if authority != b.AuthorityID {
		return v, p, ErrConflict
	}
	return v, p, nil
}

// BeginProviderEpoch persists the high-water mark and claim before open is sent.
// A crash consumes the epoch; the next owner advances it rather than recovering
// authority from a delayed reply. The occurrence row survives run replacement.
func (s *Store) BeginProviderEpoch(ctx context.Context, r Record) (out daemonproto.DispatchLifecycleOpenParams, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if err := initializeProvider(ctx, c); err != nil {
			return err
		}
		v, p, err := providerControl(ctx, c, r)
		if err != nil {
			return err
		}
		var generation int64
		err = c.QueryRowContext(ctx, `SELECT generation FROM dispatch_provider_handles WHERE authority_scope=? AND operation_key=?`, r.Scope, r.Key).Scan(&generation)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if generation < 0 || generation == math.MaxInt64 {
			return ErrConflict
		}
		generation++
		claim := uuid.NewString()
		out = daemonproto.DispatchLifecycleOpenParams{Version: 1, Binding: v.Provider.Binding, Generation: strconv.FormatInt(generation, 10), ClaimID: claim, OwnershipToken: p.token, ExpectedProviderNamespace: p.namespace}
		raw, err := json.Marshal(out)
		if err != nil {
			return ErrConflict
		}
		if _, err = daemonproto.DecodeDispatchLifecycleOpenParams(raw); err != nil {
			return ErrConflict
		}
		binding, err := json.Marshal(out.Binding)
		if err != nil {
			return ErrConflict
		}
		_, err = c.ExecContext(ctx, `INSERT INTO dispatch_provider_handles(authority_scope,operation_key,generation,claim_id,run_id,token,namespace,binding_digest) VALUES(?,?,?,?,?,'',?,?)
 ON CONFLICT(authority_scope,operation_key) DO UPDATE SET generation=excluded.generation,claim_id=excluded.claim_id,run_id=excluded.run_id,token='',namespace=excluded.namespace,binding_digest=excluded.binding_digest`, r.Scope, r.Key, generation, claim, r.Run.RunID, p.namespace, digest(binding))
		return err
	})
	if err != nil {
		return daemonproto.DispatchLifecycleOpenParams{}, err
	}
	return out, nil
}

// RecordProviderHandle accepts only the current persisted open intent. Provider
// tokens are private to control tables; inspection and submission snapshots carry
// only the non-secret candidate attachment.
func (s *Store) RecordProviderHandle(ctx context.Context, r Record, request daemonproto.DispatchLifecycleOpenParams, raw json.RawMessage) (out daemonproto.DispatchLifecycleReadParams, err error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return out, ErrConflict
	}
	if _, err = daemonproto.DecodeDispatchLifecycleOpenParams(encoded); err != nil {
		return out, err
	}
	result, err := daemonproto.DecodeDispatchLifecycleOpenResult(raw)
	if err != nil {
		return out, err
	}
	if result.Binding != request.Binding || result.ProviderNamespace != request.ExpectedProviderNamespace || result.Handle.Generation != request.Generation || result.Handle.ClaimID != request.ClaimID {
		return out, ErrConflict
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, p, err := providerControl(ctx, c, r)
		if err != nil {
			return err
		}
		if request.Binding != v.Provider.Binding || request.ExpectedProviderNamespace != p.namespace || request.OwnershipToken != p.token {
			return ErrConflict
		}
		generation, err := strconv.ParseInt(request.Generation, 10, 64)
		if err != nil {
			return ErrConflict
		}
		binding, err := json.Marshal(request.Binding)
		if err != nil {
			return ErrConflict
		}
		var token string
		err = c.QueryRowContext(ctx, `SELECT token FROM dispatch_provider_handles WHERE authority_scope=? AND operation_key=? AND generation=? AND claim_id=? AND run_id=? AND namespace=? AND binding_digest=?`, r.Scope, r.Key, generation, request.ClaimID, r.Run.RunID, p.namespace, digest(binding)).Scan(&token)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		if token != "" && token != result.Handle.Token {
			return ErrConflict
		}
		_, err = c.ExecContext(ctx, `UPDATE dispatch_provider_handles SET token=? WHERE authority_scope=? AND operation_key=?`, result.Handle.Token, r.Scope, r.Key)
		return err
	})
	if err != nil {
		return daemonproto.DispatchLifecycleReadParams{}, err
	}
	return daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: result.Binding, Handle: result.Handle, ExpectedProviderNamespace: result.ProviderNamespace}, nil
}

// CurrentProviderTarget freezes a published handle without advancing its epoch
// or taking the preparer's effect lock. The provider fences any later rotation.
func (s *Store) CurrentProviderTarget(ctx context.Context, r Record) (out daemonproto.DispatchLifecycleReadParams, err error) {
	err = s.immediate(ctx, func(c *sql.Conn) error {
		state, _, e := providerControl(ctx, c, r)
		if e != nil {
			return e
		}
		out = daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: state.Provider.Binding, ExpectedProviderNamespace: state.Provider.Namespace}
		var generation int64
		e = c.QueryRowContext(ctx, `SELECT generation,claim_id,token FROM dispatch_provider_handles WHERE authority_scope=? AND operation_key=? AND run_id=? AND namespace=?`, r.Scope, r.Key, r.Run.RunID, state.Provider.Namespace).Scan(&generation, &out.Handle.ClaimID, &out.Handle.Token)
		if errors.Is(e, sql.ErrNoRows) {
			return ErrEffectBusy
		}
		if e != nil {
			return e
		}
		if out.Handle.Token == "" {
			return ErrEffectBusy
		}
		out.Handle.Generation = strconv.FormatInt(generation, 10)
		raw, e := json.Marshal(out)
		if e != nil {
			return e
		}
		_, e = daemonproto.DecodeDispatchLifecycleReadParams(raw)
		return e
	})
	return out, err
}
