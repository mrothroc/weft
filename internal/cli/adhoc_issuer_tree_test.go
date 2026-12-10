package cli

import (
	"crypto/sha256"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

type issuerFileSnapshot struct {
	Mode   fs.FileMode
	Digest [32]byte
	Size   int64
	Mtime  int64
}

func issuerTreeSnapshot(t *testing.T, roots []string, databases ...string) map[string]issuerFileSnapshot {
	t.Helper()
	allowed := make(map[string]bool)
	for _, db := range databases {
		if info, err := os.Stat(db); err == nil && info.Mode().IsRegular() {
			allowed[db+"-wal"] = true
			allowed[db+"-shm"] = true
		}
	}
	result := make(map[string]issuerFileSnapshot)
	for _, root := range roots {
		directory, err := os.OpenRoot(root)
		if err != nil {
			t.Fatal(err)
		}
		err = fs.WalkDir(directory.FS(), ".", func(relative string, entry fs.DirEntry, walkErr error) error {
			path := filepath.Join(root, filepath.FromSlash(relative))
			if walkErr != nil {
				return walkErr
			}
			if allowed[path] {
				return nil
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			row := issuerFileSnapshot{Mode: info.Mode()}
			if info.Mode().IsRegular() {
				row.Size, row.Mtime = info.Size(), info.ModTime().UnixNano()
				file, err := directory.Open(relative)
				if err != nil {
					return err
				}
				data, err := io.ReadAll(file)
				closeErr := file.Close()
				if err != nil {
					return err
				}
				if closeErr != nil {
					return closeErr
				}
				row.Digest = sha256.Sum256(data)
			}
			result[path] = row
			return nil
		})
		if closeErr := directory.Close(); closeErr != nil {
			t.Fatal(closeErr)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return result
}
