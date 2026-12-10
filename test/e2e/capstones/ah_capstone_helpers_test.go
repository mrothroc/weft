package capstones

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func ahWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func ahFields(t *testing.T, m map[string]any, want map[string]any) {
	t.Helper()
	for k, v := range want {
		if n, ok := v.(int); ok {
			v = float64(n)
		}
		if !reflect.DeepEqual(m[k], v) {
			t.Errorf("field %s=%#v want %#v; object=%v", k, m[k], v, m)
		}
	}
}
