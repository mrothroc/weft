package storeinit

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestEmptyReadStore_Parity(t *testing.T) {
	root := t.TempDir()
	real, err := OpenSQLite(filepath.Join(root, "empty.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := real.Close(); err != nil {
			t.Errorf("close empty control store: %v", err)
		}
	})
	empty := reflect.ValueOf(&emptyReadStore{})
	existing := reflect.ValueOf(real)
	for i := 0; i < empty.NumMethod(); i++ {
		name := empty.Type().Method(i).Name
		if !strings.HasPrefix(name, "Get") && !strings.HasPrefix(name, "List") && !strings.HasPrefix(name, "Search") && !strings.HasPrefix(name, "Has") && name != "CountReleaseTasksByStatus" {
			continue
		}
		if name == "GetOrCreateAgent" {
			continue
		}
		t.Run(name, func(t *testing.T) {
			fn := empty.MethodByName(name)
			args := make([]reflect.Value, fn.Type().NumIn())
			for j := range args {
				typ := fn.Type().In(j)
				if j == 0 {
					args[j] = reflect.ValueOf(context.Background())
				} else if typ.Kind() == reflect.String {
					args[j] = reflect.ValueOf("unknown")
				} else {
					args[j] = reflect.Zero(typ)
				}
			}
			a, b := fn.Call(args), existing.MethodByName(name).Call(args)
			var ae, be error
			if !a[len(a)-1].IsNil() {
				ae = a[len(a)-1].Interface().(error)
			}
			if !b[len(b)-1].IsNil() {
				be = b[len(b)-1].Interface().(error)
			}
			if (ae == nil) != (be == nil) || errors.Is(ae, model.ErrNotFound) != errors.Is(be, model.ErrNotFound) || errors.Is(ae, model.ErrInvalid) != errors.Is(be, model.ErrInvalid) {
				t.Fatalf("error parity: empty=%v existing=%v", ae, be)
			}
			if len(a) > 1 {
				aj, _ := json.Marshal(a[0].Interface())
				bj, _ := json.Marshal(b[0].Interface())
				if string(aj) != string(bj) {
					t.Fatalf("result parity: empty=%s existing=%s", aj, bj)
				}
			}
		})
	}
}
