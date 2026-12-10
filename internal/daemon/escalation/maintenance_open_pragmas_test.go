package escalation

import (
	"path/filepath"
	"testing"
)

func TestM0FencedModeSwitchPreservesConnectionSettings(t *testing.T) {
	store, err := NewStore(filepath.Join(t.TempDir(), "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for _, setting := range []struct {
		name string
		want int
	}{{"busy_timeout", 5000}, {"foreign_keys", 1}} {
		var got int
		if err = store.db.QueryRow("PRAGMA " + setting.name).Scan(&got); err != nil || got != setting.want {
			t.Errorf("mode switch lost %s: got %d want %d: %v", setting.name, got, setting.want, err)
		}
	}
}
