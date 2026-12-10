package logsink

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"wefthq.dev/weft/internal/storepaths"

	"wefthq.dev/weft/internal/redaction"
)

const GenerationSuffix = ".generation-evidence"
const LegacyDiagnostic = redaction.LegacyLogDiagnostic
const LegacyWarning = redaction.LegacyLogWarning

// LegacyWorkerLogError never includes untrusted filenames or file contents.
type LegacyWorkerLogError struct{}

func (*LegacyWorkerLogError) Error() string     { return LegacyDiagnostic }
func (*LegacyWorkerLogError) ErrorKind() string { return "LEGACY_WORKER_LOG" }

type CaptureFileIdentityError struct{}

func (*CaptureFileIdentityError) Error() string     { return "CAPTURE_FILE_IDENTITY_UNAVAILABLE" }
func (*CaptureFileIdentityError) ErrorKind() string { return "CAPTURE_FILE_IDENTITY_UNAVAILABLE" }

type fileIdentity struct {
	Device       string
	Inode        uint64
	BirthSeconds int64
	BirthNanos   int64
}
type generationEvidence struct {
	Schema     int          `json:"evidence_schema"`
	Format     int          `json:"format"`
	Generation string       `json:"generation"`
	Role       string       `json:"role"`
	Identity   fileIdentity `json:"identity"`
	Digest     string       `json:"digest"`
}

func generationHeader(role, generation string) []byte {
	magic := "# weft-worker-log-v2\n"
	if role == "crash" {
		magic = "# weft-worker-crash-v2\n"
	}
	return []byte(magic + "[diagnostic] | generation=" + generation + " |\n")
}
func evidenceDigest(e generationEvidence) string {
	e.Digest = ""
	b, _ := json.Marshal(e)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// OpenCaptureFile exclusively creates a fresh, capture-owned generation. It
// never blesses an existing inode. Evidence is durable before accepting payload.
// The inventory retains generated metadata so later secret admission also checks
// evidence that has already been written. Open's legacy mode never calls this.
func OpenCaptureFile(path, role string, inv *redaction.Inventory, observeOpen func(string), observeWrite func(string, []byte), retained ...int) (*os.File, error) {
	if inv == nil || (role != "ordinary" && role != "crash") {
		return nil, errors.New("capture generation configuration invalid")
	}
	checked, err := storepaths.RefuseProtectedDestination(path, nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = checked.Close() }()
	path = checked.Path
	backups := DefaultMaxBackups
	if len(retained) > 0 {
		backups = retained[0]
		if backups < 0 {
			backups = DefaultMaxBackups
		}
	}
	root := path
	if role == "crash" {
		root = strings.TrimSuffix(path, CrashSuffix)
	}
	siblings, err := checkLogDestinations(root, backups)
	if err != nil {
		return nil, err
	}
	if err = siblings.Close(); err != nil {
		return nil, err
	}
	manifest, err := captureGenerationManifest(root, backups)
	if err != nil {
		return nil, err
	}
	scope := "worker-log:" + root
	var planned []string
	var generation string
	for attempt := 0; attempt < 16; attempt++ {
		var nonce [32]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return nil, err
		}
		generation = hex.EncodeToString(nonce[:])
		planned = append(append([]string(nil), manifest...), generation, string(generationHeader(role, generation)))
		if err := inv.ReplaceGeneratedScope(scope, planned); err == nil {
			break
		} else if attempt == 15 {
			return nil, err
		}
	}
	if observeOpen != nil {
		observeOpen(path)
	}
	f, err := checked.Root.OpenFile(checked.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			_ = f.Close()
		}
	}()
	if err = checked.VerifyFile(f); err != nil {
		return nil, err
	}
	id, err := captureIdentity(f)
	if err != nil {
		return nil, err
	}
	e := generationEvidence{Schema: 1, Format: 2, Role: role, Generation: generation, Identity: id}
	e.Digest = evidenceDigest(e)
	metadata, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	// Include original fields as well as their exact serialized representation.
	fields, err := redaction.MetadataValues(e)
	if err != nil {
		return nil, err
	}
	if err = inv.ReplaceGeneratedScope(scope, append(append(planned, fields...), string(metadata))); err != nil {
		return nil, err
	}
	header := generationHeader(role, generation)
	if observeWrite != nil {
		observeWrite(path, header)
	}
	if _, err = f.Write(header); err != nil {
		return nil, err
	}
	if err = f.Sync(); err != nil {
		return nil, err
	}
	side := path + GenerationSuffix
	tmp := side + ".tmp"
	if observeOpen != nil {
		observeOpen(tmp)
	}
	sideChecked, err := storepaths.RefuseProtectedDestination(side, nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sideChecked.Close() }()
	tmpName := filepath.Base(tmp)
	sf, err := sideChecked.Root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return nil, err
	}
	defer func() { _ = sf.Close() }()
	if observeWrite != nil {
		observeWrite(tmp, metadata)
	}
	if _, err = sf.Write(metadata); err != nil {
		return nil, err
	}
	if err = sf.Sync(); err != nil {
		return nil, err
	}
	if err = sf.Close(); err != nil {
		return nil, err
	}
	if err = sideChecked.VerifyPath(); err != nil {
		return nil, err
	}
	if sideChecked.Fresh() {
		err = sideChecked.Root.Link(tmpName, sideChecked.Name)
		if err == nil {
			err = sideChecked.Root.Remove(tmpName)
		}
	} else {
		err = sideChecked.Root.Rename(tmpName, sideChecked.Name)
	}
	if err != nil {
		return nil, err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	err = dir.Sync()
	_ = dir.Close()
	if err != nil {
		return nil, err
	}
	success = true
	return f, nil
}

// verifyGeneration is deliberately a predicate over the already-open data fd.
// A payload can print a header, but cannot create identity-bound sidecar evidence.
func verifyGeneration(f *os.File, path, role string) (int64, bool) {
	sf, err := openReadNoFollow(path + GenerationSuffix)
	if err != nil {
		return 0, false
	}
	defer func() { _ = sf.Close() }()
	b, err := io.ReadAll(io.LimitReader(sf, 4097))
	if err != nil || len(b) > 4096 {
		return 0, false
	}
	var e generationEvidence
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&e) != nil || dec.Decode(new(any)) != io.EOF {
		return 0, false
	}
	id, err := captureIdentity(f)
	if err != nil || e.Schema != 1 || e.Format != 2 || e.Role != role || e.Identity != id || len(e.Generation) != 64 || e.Digest != evidenceDigest(e) {
		return 0, false
	}
	nonce, err := hex.DecodeString(e.Generation)
	if err != nil || len(nonce) != 32 {
		return 0, false
	}
	header := generationHeader(role, e.Generation)
	actual := make([]byte, len(header))
	if _, err = f.ReadAt(actual, 0); err != nil || !bytes.Equal(actual, header) {
		return 0, false
	}
	return int64(len(header)), true
}

func readCaptureFile(path, role string, allowLegacy bool) (*os.File, int64, bool, error) {
	f, err := openReadNoFollow(path)
	if err != nil {
		return nil, 0, false, err
	}
	offset, marked := verifyGeneration(f, path, role)
	if !marked && !allowLegacy {
		_ = f.Close()
		return nil, 0, false, &LegacyWorkerLogError{}
	}
	return f, offset, !marked, nil
}

// Rotate both names. The unavoidable rename window fails closed for observers.
func renameGeneration(from, to string) error {
	checked, err := storepaths.RefuseProtectedDestination(to, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = checked.Close() }()
	if err = checked.VerifyPath(); err != nil {
		return err
	}
	if checked.Fresh() {
		err = checked.Root.Link(filepath.Base(from), checked.Name)
		if err == nil {
			err = checked.Root.Remove(filepath.Base(from))
		}
	} else {
		err = checked.Root.Rename(filepath.Base(from), checked.Name)
	}
	if err != nil {
		return err
	}
	side, err := storepaths.RefuseProtectedDestination(to+GenerationSuffix, nil, nil)
	if err != nil {
		return err
	}
	defer func() { _ = side.Close() }()
	if err = side.VerifyPath(); err != nil {
		return err
	}
	err = side.Root.Rename(filepath.Base(from)+GenerationSuffix, side.Name)
	if os.IsNotExist(err) {
		_ = side.Root.Remove(side.Name)
		return nil
	}
	return err
}

// Rebuild only the bounded live file manifest at generation creation. Credential
// admission retains these values until a subsequent rotation has actually pruned
// their files. The collector serializes rotation and registration in one loop.
func captureGenerationManifest(root string, backups int) ([]string, error) {
	planned := GeneratedPaths(root, backups)
	names := []string{root, CrashPath(root)}
	for n := 1; n <= backups; n++ {
		names = append(names, backupPath(root, n))
	}
	for _, name := range names {
		role := "ordinary"
		if name == CrashPath(root) {
			role = "crash"
		}
		f, offset, legacy, err := readCaptureFile(name, role, true)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if legacy {
			_ = f.Close()
			continue
		}
		header := make([]byte, offset)
		_, err = f.ReadAt(header, 0)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		sf, err := openReadNoFollow(name + GenerationSuffix)
		if err != nil {
			return nil, err
		}
		raw, err := io.ReadAll(io.LimitReader(sf, 4097))
		_ = sf.Close()
		if err != nil {
			return nil, err
		}
		if len(raw) > 4096 {
			return nil, &LegacyWorkerLogError{}
		}
		var evidence generationEvidence
		if err = json.Unmarshal(raw, &evidence); err != nil {
			return nil, &LegacyWorkerLogError{}
		}
		fields, err := redaction.MetadataValues(evidence)
		if err != nil {
			return nil, err
		}
		planned = append(planned, string(header), string(raw))
		planned = append(planned, fields...)
	}
	return planned, nil
}
