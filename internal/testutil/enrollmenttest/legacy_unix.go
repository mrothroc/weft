//go:build unix

package enrollmenttest

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/worker/runtimepath"
)

func LegacyRoot(t *testing.T) string {
	t.Helper()
	physical := func(path string) string {
		if e := os.Chmod(path, 0700); e != nil {
			t.Fatal(e)
		}
		p, e := filepath.EvalSymlinks(path)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	home := physical(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("WEFT_HOME", filepath.Join(home, ".weft"))
	t.Setenv("WEFT_DB", "")
	for _, name := range []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_AUTH_TOKEN_PATH", "WEFT_TENANT_ID", "WEFT_WORKER_CREDENTIAL"} {
		t.Setenv(name, "")
	}
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(home, "cold-cache"))
	t.Setenv(runtimepath.AuthorityEnv, physical(t.TempDir()))
	t.Setenv(runtimepath.Env, physical(t.TempDir()))
	return physical(t.TempDir())
}

type File struct {
	Bytes []byte
	Mode  os.FileMode
	Size  int64
	Mod   time.Time
	Stat  map[string]any
}

func WalkFiles(root *os.Root, parent, path string, out map[string]File) error {
	return filepath.WalkDir(path, func(p string, d os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if strings.HasSuffix(p, "daemon.db-wal") || strings.HasSuffix(p, "daemon.db-shm") {
			return nil
		}
		i, e := os.Lstat(p)
		if e != nil {
			return e
		}
		var b []byte
		if !d.IsDir() {
			relative, e := filepath.Rel(parent, p)
			if e != nil {
				return e
			}
			file, e := root.Open(relative)
			if e != nil {
				return e
			}
			b, e = io.ReadAll(file)
			if e = errors.Join(e, file.Close()); e != nil {
				return e
			}
		}
		stat := map[string]any{}
		v := reflect.ValueOf(i.Sys()).Elem()
		typ := v.Type()
		for j := 0; j < v.NumField(); j++ {
			name := typ.Field(j).Name
			if strings.HasPrefix(name, "Atim") {
				continue
			}
			stat[name] = v.Field(j).Interface()
		}
		out[p] = File{b, i.Mode(), i.Size(), i.ModTime(), stat}
		return nil
	})
}
