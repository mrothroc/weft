package executor

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1" // #nosec G505 -- Required to read SHA-1 Git repositories.
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var (
	errEffectStoreChanged             = errors.New("object store changed during observation")
	errEffectStorePlatformUnsupported = errors.New("external effect object store fence is unsupported on this platform")
)

type effectStorePlatformSupportOverrideKey struct{}

func requireEffectStorePlatform(ctx context.Context) error {
	supported := effectStoreFencePlatformSupported
	if override, ok := ctx.Value(effectStorePlatformSupportOverrideKey{}).(bool); ok {
		supported = override
	}
	if !supported {
		return errEffectStorePlatformUnsupported
	}
	return nil
}

type effectStoreView map[string]map[string]os.FileInfo

func effectObjectHash(format string) hash.Hash {
	if format == "sha1" {
		return sha1.New() // #nosec G401 -- Verify the repository's Git object format.
	}
	return sha256.New()
}

func effectHex(value string, width int) bool {
	return len(value) == width && strings.IndexFunc(value, func(ch rune) bool {
		return (ch < '0' || ch > '9') && (ch < 'a' || ch > 'f')
	}) == -1
}

// Snapshot published entries only. Git writes noncanonical temporary names
// before renaming into the loose namespace or publishing a pack/index pair.
func readEffectStoreView(ctx context.Context, dirs []string, width int) (effectStoreView, error) {
	if err := requireEffectStorePlatform(ctx); err != nil {
		return nil, err
	}
	view := make(effectStoreView, len(dirs))
	count := 0
	for _, path := range dirs {
		root, err := os.OpenRoot(path)
		if err != nil {
			return nil, errors.New("object directory unavailable")
		}
		entries, err := listEffectStore(ctx, root, width, &count)
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		view[path] = entries
	}
	return view, nil
}

func listEffectStore(ctx context.Context, root *os.Root, width int, count *int) (map[string]os.FileInfo, error) {
	info, err := root.Lstat(".")
	if err != nil {
		return nil, errors.New("object directory identity unavailable")
	}
	files := map[string]os.FileInfo{".": info}
	dirs, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, errors.New("object directory listing unavailable")
	}
	for _, entry := range dirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		if name != "pack" && !effectHex(name, 2) {
			continue
		}
		info, err := root.Lstat(name)
		if os.IsNotExist(err) {
			return nil, errEffectStoreChanged
		}
		if err != nil || !info.IsDir() {
			return nil, errors.New("invalid object storage directory")
		}
		files[name] = info
		dir, err := openEffectStoreDirectory(root, name, info)
		if err != nil {
			return nil, err
		}
		err = listEffectStoreFiles(ctx, dir, name, width, count, files)
		_ = dir.Close()
		if err != nil {
			return nil, err
		}
	}
	return files, nil
}

func listEffectStoreFiles(ctx context.Context, dir *os.Root, name string, width int, count *int, files map[string]os.FileInfo) error {
	children, err := fs.ReadDir(dir.FS(), ".")
	if err != nil {
		return errors.New("object storage listing unavailable")
	}
	for _, entry := range children {
		if err := ctx.Err(); err != nil {
			return err
		}
		child := entry.Name()
		if name == "pack" {
			stem, ext, _ := strings.Cut(child, ".")
			if !strings.HasPrefix(stem, "pack-") || !effectHex(strings.TrimPrefix(stem, "pack-"), width) ||
				(ext != "idx" && ext != "pack" && ext != "promisor") {
				continue
			}
			if ext == "promisor" {
				return errors.New("promised object graph unsupported")
			}
		} else if !effectHex(child, width-2) {
			continue
		}
		*count += 1
		if *count > effectAggregateLimit/(width+1) {
			return errors.New("object storage entry limit exceeded")
		}
		info, err := dir.Lstat(child)
		if os.IsNotExist(err) {
			return errEffectStoreChanged
		}
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("invalid published object storage file")
		}
		files[filepath.Join(name, child)] = info
	}
	return nil
}

// Pin a fanout directory once. Each leaf stat or open is then a single
// component relative to that descriptor, with the same before/after fence.
func openEffectStoreDirectory(root *os.Root, name string, info os.FileInfo) (*os.Root, error) {
	dir, err := root.OpenRoot(name)
	if os.IsNotExist(err) {
		return nil, errEffectStoreChanged
	}
	if err != nil {
		return nil, errors.New("object storage directory unavailable")
	}
	actual, err := dir.Lstat(".")
	if err != nil {
		_ = dir.Close()
		return nil, errEffectStoreChanged
	}
	same, err := sameEffectStoreEntry(info, actual)
	if err != nil {
		_ = dir.Close()
		return nil, err
	}
	if !same {
		_ = dir.Close()
		return nil, errEffectStoreChanged
	}
	return dir, nil
}

// Reuse the directory listings if their names cannot have changed. The file
// stat still fences in-place content changes, which do not touch the parent.
// A nil view means the checked publication is unchanged.
func checkEffectStoreView(ctx context.Context, before effectStoreView, dirs []string, width int) (effectStoreView, error) {
	if err := requireEffectStorePlatform(ctx); err != nil {
		return nil, err
	}
	for _, path := range dirs {
		root, err := os.OpenRoot(path)
		if err != nil {
			return nil, errors.New("object directory unavailable")
		}
		stable, err := checkEffectStoreDirectory(ctx, root, before[path])
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		if !stable {
			// A rename may have published another object, or it may only have
			// touched a Git temporary file. Reconcile the published namespace.
			after, err := readEffectStoreView(ctx, dirs, width)
			if err == nil {
				same, compareErr := sameEffectStore(before, after)
				if compareErr != nil {
					return nil, compareErr
				}
				if same {
					return nil, nil
				}
			}
			return after, err
		}
	}
	return nil, nil
}

func checkEffectStoreDirectory(ctx context.Context, root *os.Root, old map[string]os.FileInfo) (bool, error) {
	stable, err := sameEffectDirectoryStamp(root, old["."])
	if err != nil {
		return false, err
	}
	if !stable {
		return false, nil
	}
	children := make(map[string][]string)
	for path, info := range old {
		if info.IsDir() && path != "." {
			if _, ok := children[path]; !ok {
				children[path] = nil
			}
		} else if !info.IsDir() {
			parent := filepath.Dir(path)
			children[parent] = append(children[parent], path)
		}
	}
	for name, paths := range children {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		dir, err := openEffectStoreDirectory(root, name, old[name])
		if errors.Is(err, errEffectStoreChanged) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		stable, err = sameEffectDirectoryStamp(dir, old[name])
		if err != nil {
			_ = dir.Close()
			return false, err
		}
		for _, path := range paths {
			if !stable || ctx.Err() != nil {
				break
			}
			info, err := dir.Lstat(filepath.Base(path))
			if err != nil {
				stable = false
				break
			}
			stable, err = sameEffectStoreEntry(old[path], info)
			if err != nil {
				_ = dir.Close()
				return false, err
			}
		}
		if stable {
			stable, err = sameEffectDirectoryStamp(dir, old[name])
			if err != nil {
				_ = dir.Close()
				return false, err
			}
		}
		_ = dir.Close()
		if !stable || ctx.Err() != nil {
			return false, ctx.Err()
		}
	}
	return sameEffectDirectoryStamp(root, old["."])
}

func sameEffectDirectoryStamp(root *os.Root, old os.FileInfo) (bool, error) {
	if old == nil {
		return false, nil
	}
	info, err := root.Lstat(".")
	if err != nil {
		return false, nil
	}
	same, err := sameEffectStoreEntry(old, info)
	if err != nil || !same {
		return false, err
	}
	if !old.ModTime().Equal(info.ModTime()) {
		return false, nil
	}
	return sameEffectChangeTime(old, info)
}

func sameEffectStore(before, after effectStoreView) (bool, error) {
	if len(before) != len(after) {
		return false, nil
	}
	for dir, files := range before {
		current := after[dir]
		if len(files) != len(current) {
			return false, nil
		}
		for path, old := range files {
			same, err := sameEffectStoreEntry(old, current[path])
			if err != nil || !same {
				return false, err
			}
		}
	}
	return true, nil
}

// Git can publish a loose object or freshen the mtime of one it already has.
// Rehash either candidate. Preserve the checked directory and pack identities,
// and leave removals, replacements and ctime-only changes to the full retry.
func effectLooseChanges(before, after effectStoreView) (effectStoreView, error) {
	if len(before) != len(after) {
		return nil, nil
	}
	changed := make(effectStoreView)
	for dir, old := range before {
		current := after[dir]
		for path, info := range old {
			next := current[path]
			same, err := sameEffectStoreEntry(info, next)
			if err != nil {
				return nil, err
			}
			if !same && !effectLooseRefresh(path, info, next) {
				return nil, nil
			}
		}
		for path, info := range current {
			if prior := old[path]; prior != nil {
				same, err := sameEffectStoreEntry(prior, info)
				if err != nil {
					return nil, err
				}
				if same {
					continue
				}
			}
			parent := filepath.Dir(path)
			if path == "pack" || parent == "pack" {
				return nil, nil
			}
			if info.IsDir() {
				continue
			}
			if changed[dir] == nil {
				changed[dir] = make(map[string]os.FileInfo)
			}
			changed[dir][parent] = current[parent]
			changed[dir][path] = info
		}
	}
	return changed, nil
}

func effectLooseRefresh(path string, before, after os.FileInfo) bool {
	return filepath.Dir(path) != "pack" && before.Mode().IsRegular() && after != nil &&
		before.Mode() == after.Mode() && os.SameFile(before, after) && before.Size() == after.Size() &&
		after.ModTime().After(before.ModTime())
}

func sameEffectStoreEntry(a, b os.FileInfo) (bool, error) {
	if b == nil || !os.SameFile(a, b) || a.Mode() != b.Mode() {
		return false, nil
	}
	if a.IsDir() {
		return true, nil
	}
	if a.Size() != b.Size() || !a.ModTime().Equal(b.ModTime()) {
		return false, nil
	}
	return sameEffectChangeTime(a, b)
}

func openEffectStoreFile(root *os.Root, path string, info os.FileInfo) (*os.File, error) {
	file, err := openEffectStoreReadOnly(root, path)
	if err != nil {
		return nil, errors.New("published object file unavailable")
	}
	actual, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, errEffectStoreChanged
	}
	same, err := sameEffectStoreEntry(info, actual)
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !same {
		_ = file.Close()
		return nil, errEffectStoreChanged
	}
	return file, nil
}

type effectContextReader struct {
	ctx context.Context
	io.Reader
}

func (r effectContextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

type effectLooseObject struct {
	kind    string
	payload []byte
}

type effectStoreVerifier struct {
	format     string
	known      map[string]bool
	packs      []string
	loose      map[string]effectLooseObject
	looseBytes int
	zipped     io.ReadCloser
	source     *bufio.Reader
	object     *bufio.Reader
	buffer     []byte
}

func (r *effectGraphReader) verifyEffectStore(ctx context.Context, root string, view effectStoreView, format string) (map[string]bool, []string, error) {
	if err := requireEffectStorePlatform(ctx); err != nil {
		return nil, nil, err
	}
	r.verifiedLoose = nil
	v := effectStoreVerifier{format: format, known: make(map[string]bool), source: bufio.NewReader(nil), object: bufio.NewReaderSize(nil, 256), buffer: make([]byte, 64<<10)}
	for path, files := range view {
		// Reuse payloads only when Git can read objects from this one loose
		// namespace. A pack or an alternate keeps Git's object lookup on the
		// owned-object path.
		if len(view) == 1 && !hasEffectPacks(files) {
			v.loose = make(map[string]effectLooseObject)
		}
		store, err := os.OpenRoot(path)
		if err != nil {
			return nil, nil, errors.New("object directory unavailable")
		}
		err = v.verifyDirectory(ctx, r, root, store, files)
		_ = store.Close()
		if err != nil {
			return nil, nil, err
		}
	}
	r.verifiedLoose = v.loose
	slices.Sort(v.packs)
	return v.known, slices.Compact(v.packs), nil
}

func hasEffectPacks(files map[string]os.FileInfo) bool {
	for path := range files {
		if filepath.Dir(path) == "pack" {
			return true
		}
	}
	return false
}

func (v *effectStoreVerifier) verifyDirectory(ctx context.Context, r *effectGraphReader, root string, store *os.Root, files map[string]os.FileInfo) error {
	loose := make(map[string][]string)
	for path, info := range files {
		if err := ctx.Err(); err != nil {
			return effectReadFailure(ctx, "object_inventory", err)
		}
		if info.IsDir() {
			continue
		}
		fanout := filepath.Dir(path)
		if fanout == "pack" {
			base := strings.TrimSuffix(path, filepath.Ext(path))
			if files[base+".idx"] == nil || files[base+".pack"] == nil {
				return effectReadFailure(ctx, "pack_inventory", errEffectStoreChanged)
			}
			if strings.HasSuffix(path, ".idx") {
				if err := v.verifyPack(ctx, r, root, store, files, base); err != nil {
					return effectReadFailure(ctx, "pack_checksum", err)
				}
			}
			continue
		}
		loose[fanout] = append(loose[fanout], path)
	}
	for fanout, paths := range loose {
		dir, err := openEffectStoreDirectory(store, fanout, files[fanout])
		if err != nil {
			return effectReadFailure(ctx, "loose_object_verification", err)
		}
		err = v.verifyLooseDirectory(ctx, dir, files, paths)
		_ = dir.Close()
		if err != nil {
			return effectReadFailure(ctx, "loose_object_verification", err)
		}
	}
	return nil
}

func (v *effectStoreVerifier) verifyLooseDirectory(ctx context.Context, dir *os.Root, files map[string]os.FileInfo, paths []string) error {
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := v.verifyLoose(ctx, dir, path, files[path]); err != nil {
			return err
		}
	}
	return nil
}

func (v *effectStoreVerifier) verifyLoose(ctx context.Context, store *os.Root, path string, info os.FileInfo) error {
	file, err := openEffectStoreFile(store, filepath.Base(path), info)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	v.source.Reset(effectContextReader{ctx, file})
	if v.zipped == nil {
		v.zipped, err = zlib.NewReader(v.source)
	} else {
		err = v.zipped.(zlib.Resetter).Reset(v.source, nil)
	}
	if err != nil {
		return errors.Join(errors.New("invalid loose object compression"), ctx.Err())
	}
	defer func() { _ = v.zipped.Close() }()
	object := v.object
	object.Reset(v.zipped)
	header, err := object.ReadSlice(0)
	if err != nil {
		return errors.Join(errors.New("invalid loose object header"), ctx.Err())
	}
	kind, size, ok := strings.Cut(string(header[:len(header)-1]), " ")
	n, err := strconv.ParseInt(size, 10, 64)
	if !ok || err != nil || n < 0 || size != strconv.FormatInt(n, 10) ||
		(kind != "commit" && kind != "tree" && kind != "blob" && kind != "tag") {
		return errors.New("invalid loose object header")
	}
	h := effectObjectHash(v.format)
	_, _ = h.Write(header)
	body := &io.LimitedReader{R: object, N: n}
	var payload []byte
	if v.loose != nil && (kind == "commit" || kind == "tree") {
		size := n
		if kind == "commit" {
			size = min(n, int64(6+2*h.Size()))
		}
		if size <= int64(effectAdvertisementLimit-v.looseBytes) {
			payload = make([]byte, int(size))
			if _, err := io.ReadFull(body, payload); err != nil {
				return errors.Join(errors.New("unreadable loose object"), ctx.Err())
			}
			_, _ = h.Write(payload)
			v.looseBytes += len(payload)
		}
	}
	if _, err := io.CopyBuffer(h, body, v.buffer); err != nil || body.N != 0 {
		return errors.Join(errors.New("unreadable loose object"), ctx.Err())
	}
	if _, err := object.ReadByte(); err != io.EOF {
		return errors.Join(errors.New("invalid loose object contents"), ctx.Err())
	}
	if _, err := v.source.ReadByte(); err != io.EOF {
		return errors.Join(errors.New("trailing loose object data"), ctx.Err())
	}
	want := filepath.Dir(path) + filepath.Base(path)
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("loose object hash mismatch")
	}
	v.known[want] = true
	if v.loose != nil {
		v.loose[want] = effectLooseObject{kind: kind, payload: payload}
	}
	return nil
}

func (v *effectStoreVerifier) verifyPack(ctx context.Context, r *effectGraphReader, root string, store *os.Root, files map[string]os.FileInfo, base string) error {
	pack, err := openEffectStoreFile(store, base+".pack", files[base+".pack"])
	if err != nil {
		return err
	}
	defer func() { _ = pack.Close() }()
	index, err := openEffectStoreFile(store, base+".idx", files[base+".idx"])
	if err != nil {
		return err
	}
	defer func() { _ = index.Close() }()

	h := effectObjectHash(v.format)
	width := h.Size()
	packSize, indexSize := files[base+".pack"].Size(), files[base+".idx"].Size()
	var header [12]byte
	if packSize < int64(len(header)+width) || indexSize < int64(1024+2*width) {
		return errors.New("invalid pack/index size")
	}
	if _, err := pack.ReadAt(header[:], 0); err != nil || string(header[:4]) != "PACK" {
		return errors.New("invalid pack header")
	}
	if version := binary.BigEndian.Uint32(header[4:8]); version != 2 && version != 3 {
		return errors.New("unsupported pack version")
	}
	packHash, err := v.verifyTrailer(ctx, pack, packSize, h, header[:])
	if err != nil {
		return err
	}
	if "pack-"+hex.EncodeToString(packHash) != filepath.Base(base) {
		return errors.New("pack name does not match its checksum")
	}
	indexData, err := readEffectPackIndex(ctx, index, indexSize, h)
	if err != nil {
		return err
	}
	end := len(indexData)
	indexHash := indexData[end-width:]
	if !bytes.Equal(indexData[end-2*width:end-width], packHash) {
		return errors.New("pack/index checksum disagreement")
	}
	// Decode the exact checked index bytes. Git owns both index layouts and
	// large offsets. This avoids a second physical read of the index.
	data, err := r.readInventoryInput(ctx, root, bytes.NewReader(indexData), "show-index", "--object-format="+v.format)
	if err != nil {
		return err
	}
	var count uint32
	prior := ""
	for row := range strings.SplitSeq(strings.TrimSuffix(data, "\n"), "\n") {
		if data == "" {
			break
		}
		fields := strings.Fields(row)
		if len(fields) < 2 || !effectHex(fields[1], 2*width) || fields[1] <= prior {
			return errors.New("invalid pack index object ID sequence")
		}
		prior = fields[1]
		v.known[prior] = true
		count++
	}
	if count != binary.BigEndian.Uint32(header[8:]) {
		return errors.New("pack/index object count disagreement")
	}
	v.packs = append(v.packs, effectDigest([]string{hex.EncodeToString(packHash), hex.EncodeToString(indexHash)}))
	return nil
}

func readEffectPackIndex(ctx context.Context, index *os.File, size int64, h hash.Hash) ([]byte, error) {
	// A valid index is smaller than its already-bounded show-index output.
	if size > effectAggregateLimit {
		return nil, errors.New("pack index byte limit exceeded")
	}
	data := make([]byte, int(size))
	if _, err := io.ReadFull(effectContextReader{ctx, index}, data); err != nil {
		return nil, errors.Join(errors.New("pack index read failed"), ctx.Err())
	}
	trailer := len(data) - h.Size()
	h.Reset()
	_, _ = h.Write(data[:trailer])
	if !bytes.Equal(data[trailer:], h.Sum(nil)) {
		return nil, errors.New("pack index checksum mismatch")
	}
	return data, nil
}

func (v *effectStoreVerifier) verifyTrailer(ctx context.Context, file *os.File, size int64, h hash.Hash, prefix []byte) ([]byte, error) {
	h.Reset()
	_, _ = h.Write(prefix)
	start := int64(len(prefix))
	end := size - int64(h.Size())
	payload := io.NewSectionReader(file, start, end-start)
	if n, err := io.CopyBuffer(h, effectContextReader{ctx, payload}, v.buffer); err != nil || n != payload.Size() {
		return nil, errors.Join(errors.New("pack or index checksum read failed"), ctx.Err())
	}
	trailer := make([]byte, h.Size())
	if _, err := file.ReadAt(trailer, end); err != nil || !bytes.Equal(trailer, h.Sum(nil)) {
		return nil, errors.New("pack or index checksum mismatch")
	}
	return trailer, nil
}
