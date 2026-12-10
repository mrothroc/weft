package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

// computeRootFingerprint mirrors the remote daemon provider's root-scoped worker fingerprint algorithm.
//
// This byte-level contract is load-bearing: the remote provider derives child worker IDs as
// <base>.root-<fingerprint>, and the worker must predict the same ID before it
// can load or persist the child credential locally. Keep this helper aligned
// with the remote provider's implementation. The canonical input is:
//
//	"v1\x00" + strings.TrimSpace(parent_worker_id) + "\x00" + strings.TrimSpace(project_root)
//
// and the fingerprint is the first 16 lowercase hex chars of SHA-256.
func computeRootFingerprint(baseWorkerID, projectRoot string) string {
	canonical := "v1\x00" + strings.TrimSpace(baseWorkerID) + "\x00" + strings.TrimSpace(projectRoot)
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])[:16]
}

// deriveRootScopedWorkerID mirrors the remote provider's child worker ID format. The returned
// ID must match the JWT worker_id claim, the remote provider's worker record, local credential
// cache key, X-Worker-ID header, and project_root pin key to preserve the
// cross-repo leak guard.
func deriveRootScopedWorkerID(baseWorkerID, projectRoot string) string {
	return strings.TrimSpace(baseWorkerID) + ".root-" + computeRootFingerprint(baseWorkerID, projectRoot)
}

type pendingRootScopedCredentialDerivation struct {
	baseCred           workercred.Credential
	derivedID          string
	derivedSource      workercred.Source
	derivedSourceLabel string
	driftErr           *errProjectRootDrift
}

func selectEffectiveWorkerCredentialBeforeSpawn(root string) (workerCredentialSelection, *pendingRootScopedCredentialDerivation, error) {
	baseSource, baseSourceLabel, baseCred, loadErr := loadDaemonWorkerCredential()
	if loadErr != nil {
		return workerCredentialSelection{}, nil, fmt.Errorf("worker credential not found; run: weft worker register --tenant=<TENANT_ID> (see README 'Daemon worker onboarding' section): %w", loadErr)
	}

	if err := pinWorkerProjectRoot(baseCred.WorkerID, root); err != nil {
		var driftErr *errProjectRootDrift
		if !errors.As(err, &driftErr) {
			return workerCredentialSelection{}, nil, err
		}
		return selectRootScopedWorkerCredentialBeforeSpawn(root, baseSource, baseSourceLabel, baseCred, driftErr)
	}

	return workerCredentialSelection{
		source:      baseSource,
		sourceLabel: baseSourceLabel,
		credential:  baseCred,
		derived:     false,
	}, nil, nil
}

func selectRootScopedWorkerCredentialBeforeSpawn(root string, baseSource workercred.Source, baseSourceLabel string, baseCred workercred.Credential, driftErr *errProjectRootDrift) (workerCredentialSelection, *pendingRootScopedCredentialDerivation, error) {
	derivedID := deriveRootScopedWorkerID(baseCred.WorkerID, root)
	derivedSource := workercred.NewDefaultLoadChainNoEnv(derivedID)
	derivedSourceLabel := fmt.Sprintf("keychain+file:%s", derivedID)

	if cached, err := derivedSource.Load(); err == nil {
		if err := validateRootScopedCredential(cached, derivedID, baseCred.GetScope()); err != nil {
			return workerCredentialSelection{}, nil, fmt.Errorf("load cached root-scoped worker credential %q: %w", derivedID, err)
		}
		if err := pinWorkerProjectRoot(derivedID, root); err != nil {
			return workerCredentialSelection{}, nil, err
		}
		return workerCredentialSelection{
			source:      derivedSource,
			sourceLabel: derivedSourceLabel,
			credential:  cached,
			derived:     true,
		}, nil, nil
	}

	// Drift is known before the daemon plugin starts. If no cached child
	// exists, the plugin must first start with the base credential so it can
	// authenticate worker_derive_root_credential, then self-adopt the returned
	// child for subsequent worker_* calls. The host verifies and persists that
	// child in completeRootScopedWorkerCredentialDerivation before worker loop
	// startup continues.
	return workerCredentialSelection{
			source:      baseSource,
			sourceLabel: baseSourceLabel,
			credential:  baseCred,
			derived:     false,
		},
		&pendingRootScopedCredentialDerivation{
			baseCred:           baseCred,
			derivedID:          derivedID,
			derivedSource:      derivedSource,
			derivedSourceLabel: derivedSourceLabel,
			driftErr:           driftErr,
		}, nil
}

func completeRootScopedWorkerCredentialDerivation(ctx context.Context, router *plugin.ComponentRouter, root string, pending *pendingRootScopedCredentialDerivation) (workerCredentialSelection, error) {
	if pending == nil {
		return workerCredentialSelection{}, fmt.Errorf("root-scoped worker credential derivation is missing pending state")
	}
	derivedCred, err := deriveRootScopedWorkerCredentialViaPlugin(ctx, router, pending.baseCred, root)
	if err != nil {
		return workerCredentialSelection{}, fmt.Errorf("%w\n\nderive root-scoped worker credential over daemon plugin stdio: %v", pending.driftErr, err)
	}
	if err := validateRootScopedCredential(derivedCred, pending.derivedID, pending.baseCred.GetScope()); err != nil {
		return workerCredentialSelection{}, fmt.Errorf("derive root-scoped worker credential over daemon plugin stdio: %w", err)
	}
	if err := pending.derivedSource.Save(derivedCred); err != nil {
		return workerCredentialSelection{}, fmt.Errorf("save root-scoped worker credential %q: %w", pending.derivedID, err)
	}
	if err := pinWorkerProjectRoot(pending.derivedID, root); err != nil {
		return workerCredentialSelection{}, err
	}
	return workerCredentialSelection{
		source:      pending.derivedSource,
		sourceLabel: pending.derivedSourceLabel,
		credential:  derivedCred,
		derived:     true,
	}, nil
}

func deriveRootScopedWorkerCredentialViaPlugin(ctx context.Context, router *plugin.ComponentRouter, baseCred workercred.Credential, projectRoot string) (workercred.Credential, error) {
	backend := &pluginWorkerBackend{router: router}
	var out daemonproto.WorkerDeriveRootCredentialResult
	if err := backend.routeDirect(ctx, daemonproto.MethodWorkerDeriveRootCredential, daemonproto.WorkerDeriveRootCredentialParams{ProjectRoot: projectRoot}, &out); err != nil {
		return workercred.Credential{}, err
	}
	wantFingerprint := computeRootFingerprint(baseCred.WorkerID, projectRoot)
	wantWorkerID := deriveRootScopedWorkerID(baseCred.WorkerID, projectRoot)
	if out.ParentWorkerID != baseCred.WorkerID {
		return workercred.Credential{}, fmt.Errorf("parent_worker_id = %q, want %q", out.ParentWorkerID, baseCred.WorkerID)
	}
	if out.RootFingerprint != wantFingerprint {
		return workercred.Credential{}, fmt.Errorf("root_fingerprint = %q, want %q", out.RootFingerprint, wantFingerprint)
	}
	if out.WorkerID != wantWorkerID {
		return workercred.Credential{}, fmt.Errorf("worker_id = %q, want derived worker_id %q", out.WorkerID, wantWorkerID)
	}
	if err := validateRootScopedCredential(out.Credential, wantWorkerID, baseCred.GetScope()); err != nil {
		return workercred.Credential{}, err
	}
	return out.Credential, nil
}

func validateRootScopedCredential(credential workercred.Credential, wantWorkerID, wantScopeID string) error {
	if err := validateWorkerCredential(credential); err != nil {
		return err
	}
	if credential.WorkerID != wantWorkerID {
		return fmt.Errorf("worker_id = %q, want derived worker_id %q", credential.WorkerID, wantWorkerID)
	}
	if credential.GetScope() != wantScopeID {
		return fmt.Errorf("scope_id = %q, want %q", credential.GetScope(), wantScopeID)
	}
	return nil
}
