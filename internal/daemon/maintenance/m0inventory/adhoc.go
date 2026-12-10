package m0inventory

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/sqliteguard"
)

// SourceRefusal carries an existing neutral maintenance refusal. The transport
// composition supplies its method/session/operation correlation when framing it.
type SourceRefusal struct {
	Code, Kind string
	cause      error
}

func (e *SourceRefusal) Error() string { return fmt.Sprintf("%s: %v", e.Kind, e.cause) }
func (e *SourceRefusal) Unwrap() error { return e.cause }

// WithQuiescence lends only an observation scope. A final caller must already
// hold the cohort start/drain barriers and the physical file's writer reservation.
// It compares the retained checkpoint before its continuation can install the
// existing fence. It never starts a session itself or reuses a copied clear flag.
func WithQuiescence(ctx context.Context, cfg adhoclease.Config, expectedDigest string, accept func(string) error) error {
	if accept == nil || expectedDigest != "" && !daemonproto.ValidLifecycleDigest(expectedDigest) {
		return &SourceRefusal{Code: "CONFLICT", Kind: "maintenance_prerequisite_unresolved", cause: errors.New("invalid observation binding")}
	}
	return withNativeQuiescence(ctx, cfg, expectedDigest, accept)
}

type witnessExportCallbackKey struct{}

// WithWitnessExport is the host-only M0 projection port. It supplies data,
// never backup completeness, source exclusion or another effect authority.
func WithWitnessExport(ctx context.Context, cfg adhoclease.Config, expectedDigest string, accept func(string, daemonproto.MaintenancePayload) error) error {
	if accept == nil || !sqliteguard.PreparedObservationMatches(ctx, cfg.Path) {
		return &SourceRefusal{Code: "CONFLICT", Kind: "maintenance_exclusion_unavailable", cause: errors.New("missing prepared observation lifetime")}
	}
	return WithQuiescence(context.WithValue(ctx, witnessExportCallbackKey{}, accept), cfg, expectedDigest, func(string) error { return nil })
}

func withNativeQuiescence(ctx context.Context, cfg adhoclease.Config, expectedDigest string, accept func(string) error) error {
	var continuationErr error
	err := adhoclease.WithMaintenanceQuiescence(ctx, cfg, func(observed adhoclease.MaintenanceQuiescence) error {
		if !observed.Clear || !daemonproto.ValidLifecycleDigest(observed.EvidenceDigest) {
			return &SourceRefusal{Code: "INTERNAL_ERROR", Kind: "maintenance_integrity_failure", cause: errors.New("incomplete native observation")}
		}
		if expectedDigest != "" && expectedDigest != observed.EvidenceDigest {
			return &SourceRefusal{Code: "CONFLICT", Kind: "maintenance_source_drift", cause: errors.New("native source checkpoint changed")}
		}
		if accept == nil {
			return &SourceRefusal{Code: "CONFLICT", Kind: "maintenance_exclusion_unavailable", cause: errors.New("missing native continuation")}
		}
		if export, ok := ctx.Value(witnessExportCallbackKey{}).(func(string, daemonproto.MaintenancePayload) error); ok {
			payload, e := observed.ExportMaintenanceWitness(ctx)
			if e != nil {
				return e
			}
			continuationErr = export(observed.EvidenceDigest, payload)
		} else {
			continuationErr = accept(observed.EvidenceDigest)
		}
		return continuationErr
	})
	if continuationErr != nil {
		return err
	}
	var native *adhoclease.MaintenanceQuiescenceError
	if !errors.As(err, &native) {
		return err
	}
	kind, code := "maintenance_recovery_required", "CONFLICT"
	switch native.Reason {
	case "owner_absent":
		kind = "maintenance_prerequisite_unresolved"
	case "grants_active", "bindings_active", "effects_unresolved", "drain_unproven":
		kind = "maintenance_quiescence_unproven"
	case "exclusion_unavailable":
		kind = "maintenance_exclusion_unavailable"
	case "source_changed":
		kind = "maintenance_source_drift"
	case "observation_unavailable":
		kind, code = "maintenance_storage_unavailable", "INTERNAL_ERROR"
	}
	return &SourceRefusal{Code: code, Kind: kind, cause: err}
}
