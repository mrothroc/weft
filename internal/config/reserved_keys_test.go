package config

import "testing"

// TestReservedPluginKey pins the reserved set: design.enforcement_enabled and
// the auth.* namespace are reserved (a plugin may not declare them), while an
// ordinary key and a host key are not "reserved" by this predicate.
func TestReservedPluginKey(t *testing.T) {
	reserved := []string{"design.enforcement_enabled", "auth.web_app_url", "auth.api_url"}
	for _, name := range reserved {
		if reason, ok := ReservedPluginKey(name); !ok || reason == "" {
			t.Errorf("ReservedPluginKey(%q) = (%q, %v), want reserved with a reason", name, reason, ok)
		}
	}
	for _, name := range []string{"acme.enabled", "acme.auth_mode", "process"} {
		if _, ok := ReservedPluginKey(name); ok {
			t.Errorf("ReservedPluginKey(%q) = reserved, want not reserved", name)
		}
	}
}

// TestNewKeySet_DropsReserved is the HIGH-severity guard: NewKeySet must drop a
// reserved plugin key even though it is NOT a host Keys() member (KnownKey is
// false for it). Before the reservation, an installed/third-party plugin could
// smuggle design.enforcement_enabled (or an auth.* key) in via config_keys and
// have it accepted, tier-merged, and forwarded. This test FAILS pre-fix (the
// key was admitted) and PASSES with the reservation.
func TestNewKeySet_DropsReserved(t *testing.T) {
	ks := NewKeySet([]PluginKeySpec{
		{Name: "design.enforcement_enabled", Type: PluginKeyBool},
		{Name: "auth.web_app_url", Type: PluginKeyString},
		{Name: "acme.enabled", Type: PluginKeyBool}, // benign, must survive
	})
	if _, ok := ks.PluginSpec("design.enforcement_enabled"); ok {
		t.Error("NewKeySet admitted reserved key design.enforcement_enabled; it must be dropped")
	}
	if _, ok := ks.PluginSpec("auth.web_app_url"); ok {
		t.Error("NewKeySet admitted reserved auth.* key; it must be dropped")
	}
	if ks.Known("design.enforcement_enabled") {
		t.Error("Known(design.enforcement_enabled) = true after NewKeySet drop; want false")
	}
	if _, ok := ks.PluginSpec("acme.enabled"); !ok {
		t.Error("NewKeySet dropped the benign key acme.enabled; only reserved keys should be dropped")
	}
}
