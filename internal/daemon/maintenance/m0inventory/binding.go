package m0inventory

import (
	"context"
	"errors"
	"os"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/sqliteguard"
)

// QuiescenceBinding binds an inventoried file and checkpoint, not a cached clear
// flag. It exposes neither artifact bytes nor a backup-coverage assertion.
// Every With obtains a fresh bounded native scope and keeps it through accept.
type QuiescenceBinding struct {
	config           adhoclease.Config
	identity, digest string
}

func BindQuiescence(cfg adhoclease.Config, identity, digest string) (*QuiescenceBinding, error) {
	if !public.ValidLifecycleID(identity) || !public.ValidLifecycleDigest(digest) {
		return nil, &SourceRefusal{Code: "CONFLICT", Kind: "maintenance_prerequisite_unresolved", cause: errors.New("invalid observation binding")}
	}
	binding := &QuiescenceBinding{config: cfg, identity: identity, digest: digest}
	if err := binding.verifyIdentity(); err != nil {
		return nil, err
	}
	return binding, nil
}
func (b *QuiescenceBinding) verifyIdentity() error {
	actual, err := sqliteguard.FileIdentity(b.config.Path)
	if err != nil {
		kind, code := "maintenance_storage_unavailable", "INTERNAL_ERROR"
		if errors.Is(err, os.ErrNotExist) {
			kind, code = "maintenance_prerequisite_unresolved", "CONFLICT"
		}
		return &SourceRefusal{Code: code, Kind: kind, cause: err}
	}
	if actual != b.identity {
		return &SourceRefusal{Code: "CONFLICT", Kind: "maintenance_source_drift", cause: errors.New("native source identity changed")}
	}
	return nil
}
func (b *QuiescenceBinding) With(ctx context.Context, accept func(string) error) error {
	if b == nil || accept == nil {
		return &SourceRefusal{Code: "CONFLICT", Kind: "maintenance_prerequisite_unresolved", cause: errors.New("missing observation continuation")}
	}
	if err := b.verifyIdentity(); err != nil {
		return err
	}
	return WithQuiescence(ctx, b.config, b.digest, func(digest string) error {
		if err := b.verifyIdentity(); err != nil {
			return err
		}
		return accept(digest)
	})
}
