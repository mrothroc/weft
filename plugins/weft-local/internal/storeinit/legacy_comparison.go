package storeinit

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"wefthq.dev/weft/internal/quest/migrate"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

const legacyChoice = "Compare record counts and activity timestamps for both stores, including WAL, with " + LegacyMigrationCommand + ". If the newer canonical store holds the work you want to keep, archive the legacy family with --archive-legacy --confirm-preview <id>. Use cutover only if the legacy store is authoritative and the canonical destination is vacant. Inspect the actual records if evidence conflicts."

type legacyComparison struct {
	legacy, canonical           []migrate.StoreFileEvidence
	legacyState, canonicalState sqlite.LegacyStoreState
}

func (c *legacyCutover) compare(ctx context.Context, result *migrate.ProjectStoreResult) (comparison legacyComparison, err error) {
	if result.DryRun {
		result.Advice = legacyChoice
	}
	stage := ".legacy-preview-" + rand.Text()
	if err := c.root.Mkdir(stage, 0700); err != nil {
		return comparison, err
	}
	defer func() { err = errors.Join(err, c.root.RemoveAll(stage)) }()
	for _, item := range []struct {
		path  string
		files *[]migrate.StoreFileEvidence
		state *sqlite.LegacyStoreState
	}{
		{result.SourceDB, &comparison.legacy, &comparison.legacyState},
		{result.SDLCDB, &comparison.canonical, &comparison.canonicalState},
	} {
		evidence, state, inspectErr := c.inspectFamily(ctx, stage, filepath.Base(item.path))
		evidence.Path = item.path
		result.Comparison = append(result.Comparison, evidence)
		*item.files, *item.state = evidence.Files, state
		err = errors.Join(err, inspectErr)
	}
	if err == nil {
		err = c.verifyComparison(ctx, comparison)
	}
	return comparison, err
}

func (c *legacyCutover) inspectFamily(ctx context.Context, stage, base string) (evidence migrate.StoreEvidence, state sqlite.LegacyStoreState, err error) {
	evidence.Status = "unknown"
	defer func() {
		if err != nil {
			evidence.Error = err.Error()
		}
	}()
	for _, suffix := range append([]string{""}, legacyCompanions...) {
		name := base + suffix
		file, exists, err := c.captureMember(ctx, name, filepath.Join(stage, name), false)
		if err != nil {
			return evidence, state, err
		}
		if exists {
			evidence.Files = append(evidence.Files, file)
		}
	}
	if len(evidence.Files) == 0 {
		evidence.Status = "absent"
		return evidence, state, nil
	}
	if len(evidence.Files) == 1 && evidence.Files[0].Name == base && evidence.Files[0].Size == 0 {
		evidence.Status = "empty"
		return evidence, state, nil
	}
	if evidence.Files[0].Name != base || evidence.Files[0].Size == 0 {
		return evidence, state, errors.New("SQLite family has no nonempty main file")
	}
	// The WAL index belongs to the original process environment. Rebuild it in
	// scratch from the captured WAL, preserving the original SHM as evidence.
	if err := c.root.Remove(filepath.Join(stage, base+"-shm")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return evidence, state, err
	}
	state, evidence.Tables, err = sqlite.InspectLegacyComparison(ctx, filepath.Join(c.root.Name(), stage, base))
	if err == nil {
		evidence.Status = "readable"
	}
	return evidence, state, err
}

func (c *legacyCutover) verifyComparison(ctx context.Context, comparison legacyComparison) error {
	if err := c.verifyRoot(); err != nil {
		return err
	}
	for _, family := range []struct {
		base string
		want []migrate.StoreFileEvidence
	}{{storepaths.LegacyProjectDBFileName, comparison.legacy}, {storepaths.ProjectDBFileName, comparison.canonical}} {
		var actual []migrate.StoreFileEvidence
		for _, suffix := range append([]string{""}, legacyCompanions...) {
			file, exists, err := c.captureMember(ctx, family.base+suffix, "", false)
			if err != nil {
				return err
			}
			if exists {
				actual = append(actual, file)
			}
		}
		if !slices.Equal(family.want, actual) {
			return fmt.Errorf("%s changed during inspection", family.base)
		}
	}
	return nil
}

func (c *legacyCutover) captureMember(ctx context.Context, name, copyTo string, durable bool) (evidence migrate.StoreFileEvidence, exists bool, err error) {
	if err := ctx.Err(); err != nil {
		return evidence, false, err
	}
	before, err := optionalRegular(c.root, name)
	if err != nil || before == nil {
		return evidence, false, err
	}
	file, err := c.root.Open(name)
	if err != nil {
		return evidence, true, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	actual, err := file.Stat()
	if err != nil || !sameLegacyFile(before, actual) {
		return evidence, true, errors.Join(err, errors.New("store member changed while opening"))
	}
	identity, err := sqliteguard.FileIdentity(filepath.Join(c.root.Name(), name))
	if err != nil {
		return evidence, true, err
	}
	digest := sha256.New()
	var writer io.Writer = digest
	var target *os.File
	if copyTo != "" {
		target, err = c.root.OpenFile(copyTo, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return evidence, true, err
		}
		defer func() { err = errors.Join(err, target.Close()) }()
		writer = io.MultiWriter(digest, target)
	}
	size, err := io.Copy(writer, file)
	if err != nil {
		return evidence, true, err
	}
	if durable {
		if err := c.syncHandle("archive-recovery-file", target); err != nil {
			return evidence, true, err
		}
	}
	after, err := optionalRegular(c.root, name)
	if err != nil || !sameLegacyFile(before, after) || size != before.Size() {
		return evidence, true, errors.Join(err, errors.New("store member changed during capture"))
	}
	return migrate.StoreFileEvidence{
		Name: name, Size: size, Modified: before.ModTime().UTC(),
		SHA256: hex.EncodeToString(digest.Sum(nil)), Identity: identity,
	}, true, nil
}

func (c *legacyCutover) previewID(comparison legacyComparison) (string, error) {
	payload, err := json.Marshal([]any{"archive-legacy/v1", c.root.Name(), comparison.legacy, comparison.canonical})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	return hex.EncodeToString(digest[:]), nil
}
