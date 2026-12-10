package pluginserver

import (
	"errors"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestAdhocCoordinatorNilStoreRefusesBeforeInspection(t *testing.T) {
	t.Parallel()
	for _, typed := range []bool{false, true} {
		for _, method := range []string{"Inspect", "Apply"} {
			t.Run(method+map[bool]string{false: "/nil", true: "/typed-nil"}[typed], func(t *testing.T) {
				defer func() {
					if p := recover(); p != nil {
						t.Errorf("nil store panicked: %v", p)
					}
				}()
				f := newCoordFixture(t)
				p := daemonproto.AdhocEffectParams{}
				var err error
				c := service.AdhocTaskCoordinator{Root: f.root, TaskService: func(storage.Store) *service.TaskService { t.Fatal("nil store reached task service"); return nil }}
				if typed {
					c.Store = (*sqlite.SQLiteStore)(nil)
				}
				if method == "Inspect" {
					_, err = c.Inspect(t.Context(), p)
				} else {
					_, err = c.Apply(t.Context(), p)
				}
				if !errors.Is(err, model.ErrConflict) {
					t.Fatalf("missing typed configuration refusal: %v", err)
				}
			})
		}
	}
}
