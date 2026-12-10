package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/storepaths"
)

// ExpectedStoreRefusal remains an alias for callers classifying boot refusals.
type ExpectedStoreRefusal = storepaths.ExpectedStoreRefusal

// prepareStorageReadiness keeps persistent boot stat-only and single-verb readiness explicit.
func prepareStorageReadiness(router *plugin.ComponentRouter, db, projectRoot string, isReadVerb, explicitDB, canonicalAbsent, persistent bool, stat func(string) (os.FileInfo, error)) error {
	if explicitDB {
		if err := validateExplicitStorageSelection(router); err != nil {
			return err
		}
	}
	if router.StorageProviderConsumesLocalStore() && db != "" {
		policy, err := storepaths.EvaluateRead(db, projectRoot, stat)
		var refusal *ExpectedStoreRefusal
		if err != nil && !errors.As(err, &refusal) {
			return err
		}
		if !persistent && projectRoot != "" {
			if err := probeLegacyStore(router, policy.Path); err != nil {
				return err
			}
		}
		if err != nil && isReadVerb && !persistent {
			return err
		}
		if policy.Absent && !isReadVerb {
			return nil // The provider opens an absent store when it receives a mutation.
		}
		if policy.CanonicalAbsent {
			if canonicalAbsent {
				return nil
			}
			if isReadVerb && !persistent {
				return &ExpectedStoreRefusal{Path: policy.Path, Canonical: policy.Canonical, CanonicalMatch: true}
			}
		}
	}
	if persistent {
		return nil
	}
	return probeStorageReadiness(router)
}

func validateExplicitStorageSelection(router *plugin.ComponentRouter) error {
	if !router.StorageProviderConsumesLocalStore() {
		return fmt.Errorf("--db/WEFT_DB cannot select storage for active provider %q: it does not consume a local store; its storage is controlled by provider configuration and credentials, not a local file. Remove --db and unset WEFT_DB to use that provider, or activate a provider declaring consumes_local_store to select a local store", router.StorageProviderName())
	}
	return nil
}

// WithCanonicalStorePolicy requests path policy evaluation for this construction.
// It does not itself authorize absent reads.
func WithCanonicalStorePolicy(ctx context.Context, allowAbsentReads bool) context.Context {
	return context.WithValue(ctx, canonicalStorePolicyKey{}, &canonicalStorePolicy{allowAbsentReads: allowAbsentReads})
}

type canonicalStorePolicyKey struct{}
type canonicalStorePolicy struct {
	allowAbsentReads bool
	standalone       *plugin.SelectedStoreReadAdmission
}

// WithStandaloneStoreReadPolicy carries the auth loader's preflight decision.
func WithStandaloneStoreReadPolicy(ctx context.Context, admission plugin.SelectedStoreReadAdmission) context.Context {
	return context.WithValue(ctx, canonicalStorePolicyKey{}, &canonicalStorePolicy{allowAbsentReads: true, standalone: &admission})
}

func prepareStoreReadPolicy(pm *plugin.PluginManager, db, root string, policy *canonicalStorePolicy, stat func(string) (os.FileInfo, error)) (bool, error) {
	if policy == nil {
		return false, nil
	}
	if policy.standalone != nil {
		return policy.standalone.Apply(pm)
	}
	bindings := pm.ComponentBindings("storage")
	if len(bindings) == 0 {
		return false, nil
	}
	owner, ok := pm.GetPlugin(bindings[0].Owner)
	if !ok || owner.Discovered.Manifest == nil || !owner.Discovered.Manifest.ConsumesLocalStore {
		return false, nil
	}
	evaluated, err := storepaths.EvaluateRead(db, root, stat)
	if err != nil {
		var refusal *ExpectedStoreRefusal
		if !errors.As(err, &refusal) {
			return false, err
		}
	}
	plugin.ApplySelectedStoreReadPolicy(pm, evaluated, policy.allowAbsentReads)
	return evaluated.CanonicalAbsent, nil
}

func probeLegacyStore(router *plugin.ComponentRouter, selected string) error {
	if router.StorageProviderTransport() != "stdio" || router.StorageProviderName() != "weft-local" {
		return nil
	}
	// Use the same family directory as the provider, including explicit aliases.
	// Let the provider classify indeterminate paths.
	dir, err := storepaths.ProjectFamilyDir(selected)
	if err == nil && (dir == "" || !storepaths.LegacyProjectDBMayExist(filepath.Join(dir, storepaths.ProjectDBFileName))) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, pe, err := storageclient.New(router).Route(ctx, migrate.ProjectStoreMethod, migrate.ProjectStoreRequest{Operation: "inspect"})
	if err != nil {
		return err
	}
	if pe != nil && !storageReadinessUnsupported(pe) {
		return pe
	}
	return nil
}
