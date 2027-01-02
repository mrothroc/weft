package readverb

import "testing"

func TestIsRead(t *testing.T) {
	for _, action := range []string{"list", "get", "search", "has", "list_items", "get_by_key", "search-items", "has-active", "await", "suggest"} {
		if !IsRead(action) {
			t.Errorf("read %q classified as write", action)
		}
	}
	for _, action := range []string{"create", "update", "unknown", "await_write", "suggest_write", "getter", "get_or_create", "get_or_create_item", "get-or-create", "get-or-create-item"} {
		if IsRead(action) {
			t.Errorf("write %q classified as read", action)
		}
	}
}
