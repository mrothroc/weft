package sqliteguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// ReadChunk reads data only. The native owner must obtain a from its retained
// receipt and bind header to that receipt's source/session before calling it.
// Neither the native path nor this method is a transport authority or selector.
func (a SnapshotArtifact) ReadChunk(ctx context.Context, header public.MaintenanceArtifact, offset, limit uint64) (out public.MaintenanceArtifact, err error) {
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if limit == 0 || limit > 1<<20 || offset > header.SizeBytes || header.ContentDigest != a.Digest || header.LogicalDigest != a.Fingerprint || !public.ValidLifecycleDigest(header.ContentDigest) || !public.ValidLifecycleDigest(header.SchemaDigest) || !public.ValidLifecycleID(header.ArtifactID) || !public.ValidLifecycleID(header.SourceID) || !public.ValidLifecycleID(header.SourceIdentity) || !filepath.IsAbs(a.Path) || filepath.Clean(a.Path) != a.Path {
		return out, ErrConflict
	}
	if err = verifyArtifact(a); err != nil {
		return out, err
	}
	root, err := os.OpenRoot(filepath.Dir(a.Path))
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	file, err := root.Open(filepath.Base(a.Path))
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	before, err := root.Lstat(filepath.Base(a.Path))
	if err != nil {
		return out, err
	}
	opened, err := file.Stat()
	if err != nil {
		return out, err
	}
	if header.SizeBytes > math.MaxInt64 || offset > math.MaxInt64 {
		return out, ErrConflict
	}
	if !opened.Mode().IsRegular() || !os.SameFile(before, opened) || opened.Size() != int64(header.SizeBytes) {
		return out, ErrConflict
	}
	n := min(limit, header.SizeBytes-offset)
	data := make([]byte, int(n))
	read, readErr := file.ReadAt(data, int64(offset))
	if read != len(data) {
		return out, ErrConflict
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return out, readErr
	}
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	after, err := root.Lstat(filepath.Base(a.Path))
	if err != nil {
		return out, err
	}
	if !os.SameFile(opened, after) || opened.Size() != after.Size() || !opened.ModTime().Equal(after.ModTime()) {
		return out, ErrConflict
	}
	// Recheck content too: an in-place edit need not replace the inode.
	if err = verifyArtifact(a); err != nil {
		return out, err
	}
	out = header
	out.Offset = offset
	out.Data = data
	out.Complete = offset+n == header.SizeBytes
	return out, nil
}

// ReadInventory runs only the owner's fixed read callback on a query-only
// snapshot. It cannot stage, repair, acknowledge or invoke a writer callback.
func (o *Owner) ReadInventory(ctx context.Context, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	method := public.MethodMaintenanceSourceInventory
	if err = o.PreflightMaintenance(method, p); err != nil {
		return out, err
	}
	db, err := o.sessionReader(ctx)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	c, err := db.Conn(ctx)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	if _, err = c.ExecContext(OwnerReadContext(ctx), "BEGIN"); err != nil {
		return out, err
	}
	defer func() { _, _ = c.ExecContext(OwnerReadContext(context.WithoutCancel(ctx)), "ROLLBACK") }()
	state, err := o.read(ctx, c)
	if err != nil {
		return out, err
	}
	if !sessionMatches(state, p.Session) || p.Session.Epoch != strconv.FormatInt(state.Epoch, 10) {
		return out, ErrConflict
	}
	heads, err := o.sessionHeads(ctx, c, state)
	if err != nil {
		return out, err
	}
	out, err = o.config.Operate(OwnerReadContext(ctx), c, state, method, p, heads)
	if err != nil {
		return out, err
	}
	out.Version = public.MaintenanceVersion
	out.Session = p.Session
	out.Phase = state.Phase
	out.Checkpoints = heads
	raw, err := public.EncodeMaintenanceResult(method, out)
	if err != nil {
		return out, err
	}
	_, err = public.DecodeMaintenanceResponse(method, p, raw)
	return out, err
}

// ReadRetainedArtifact serves only an already receipted image on one query-only
// session snapshot. The request contains IDs and offsets, never a native path.
// Creating the original image stays in the owner's Snapshot/Execute callback.
func (o *Owner) ReadRetainedArtifact(ctx context.Context, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	method := public.MethodMaintenanceSnapshot
	if err = o.PreflightMaintenance(method, p); err != nil {
		return out, err
	}
	if p.ArtifactID == "" {
		return out, ErrConflict
	}
	db, err := o.sessionReader(ctx)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	c, err := db.Conn(ctx)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	if _, err = c.ExecContext(OwnerReadContext(ctx), "BEGIN"); err != nil {
		return out, err
	}
	defer func() { _, _ = c.ExecContext(OwnerReadContext(context.WithoutCancel(ctx)), "ROLLBACK") }()
	state, err := o.read(ctx, c)
	if err != nil {
		return out, err
	}
	if !sessionMatches(state, p.Session) || p.Session.Epoch != strconv.FormatInt(state.Epoch, 10) {
		return out, ErrConflict
	}
	heads, err := o.sessionHeads(ctx, c, state)
	if err != nil {
		return out, err
	}
	original, err := o.operation(ctx, c, state, method, p)
	if err != nil {
		return out, err
	}
	if len(original.Result.Artifacts) != 1 || len(original.Result.Exports) != 1 || original.Result.Artifacts[0].ArtifactID != p.ArtifactID {
		return out, ErrConflict
	}
	var raw []byte
	var epoch int64
	var kind, target, digest string
	step := "maintenance:artifact:" + public.MaintenanceBytesDigest([]byte(p.OperationID))
	err = c.QueryRowContext(OwnerReadContext(ctx), "SELECT epoch,kind,target_id,command_digest,original FROM "+o.config.Receipts+" WHERE migration_id=? AND step_id=?", state.Plan.ID, step).Scan(&epoch, &kind, &target, &digest, &raw)
	if err != nil {
		return out, err
	}
	var artifact SnapshotArtifact
	if err = jsonstrict.Decode(raw, &artifact); err != nil {
		return out, err
	}
	if epoch <= 0 || epoch > state.Epoch || kind != "inventory" || target != state.Plan.ID || !public.ValidLifecycleDigest(digest) || artifact.Path != filepath.Join(filepath.Dir(o.config.SourcePath), "maintenance", digest, "snapshot") {
		return out, ErrConflict
	}
	header := original.Result.Artifacts[0]
	exported := original.Result.Exports[0]
	if exported.Kind != "snapshot" || exported.ArtifactID != header.ArtifactID || exported.ArtifactDigest != artifact.Digest {
		return out, ErrConflict
	}
	chunk, err := artifact.ReadChunk(ctx, header, p.Offset, p.MaxBytes)
	if err != nil {
		return out, err
	}
	out = original.Result
	out.Session = p.Session
	out.Phase = state.Phase
	out.Checkpoints = heads
	out.Artifacts = []public.MaintenanceArtifact{chunk}
	encoded, err := public.EncodeMaintenanceResult(method, out)
	if err != nil {
		return out, err
	}
	_, err = public.DecodeMaintenanceResponse(method, p, encoded)
	return out, err
}

// VerifyChunks validates a complete ordered image without buffering or publishing
// another copy. A caller must not acknowledge an incomplete assembly.
func (a SnapshotArtifact) VerifyChunks(header public.MaintenanceArtifact, chunks []public.MaintenanceArtifact) error {
	if header.ContentDigest != a.Digest || !public.ValidLifecycleDigest(a.Digest) || len(chunks) == 0 {
		return ErrConflict
	}
	canonical := func(v public.MaintenanceArtifact) public.MaintenanceArtifact {
		v.Offset = 0
		v.Data = nil
		v.Complete = false
		return v
	}
	expected := canonical(header)
	digest := sha256.New()
	var offset uint64
	for i, chunk := range chunks {
		if !reflect.DeepEqual(canonical(chunk), expected) || chunk.Offset != offset || len(chunk.Data) > 1<<20 || offset > header.SizeBytes || uint64(len(chunk.Data)) > header.SizeBytes-offset {
			return ErrConflict
		}
		end := offset + uint64(len(chunk.Data))
		if chunk.Complete != (end == header.SizeBytes) || chunk.Complete != (i == len(chunks)-1) || !chunk.Complete && len(chunk.Data) == 0 {
			return ErrConflict
		}
		_, _ = digest.Write(chunk.Data)
		offset = end
	}
	if offset != header.SizeBytes || hex.EncodeToString(digest.Sum(nil)) != a.Digest {
		return ErrConflict
	}
	return nil
}
