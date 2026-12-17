package config

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestManagedCommitIdentity(t *testing.T) {
	home, project := setTestHome(t), t.TempDir()
	check := func(want string) {
		t.Helper()
		got, err := Resolve(project)
		if err != nil {
			t.Fatal(err)
		}
		if got.CommitIdentity.String() != want {
			t.Fatalf("identity %q, want %q", got.CommitIdentity, want)
		}
	}
	check("Weft Engine <engine@weft.invalid>")
	const user = "François René <team+bot@example.invalid>"
	if err := WriteKey(home, CommitIdentityKey, user); err != nil {
		t.Fatal(err)
	}
	check(user)
	const local = "Project <local@example.invalid>"
	if err := WriteKey(project, CommitIdentityKey, local); err != nil {
		t.Fatal(err)
	}
	check(local)
	for _, bad := range []any{
		nil, 42, "", "bad", " <x@y>", "Private <x>", "Private <x@>",
		"Private <@y>", "Private <x@x@y>", "Private <x@ y>", "Private <x@y> more", "Private. <x@y>",
		"Private <a@b> <c@d>", "Private\r\nName <a@b>", "Private\x00 <a@b>",
	} {
		if err := WriteKey(project, CommitIdentityKey, bad); err == nil || !strings.Contains(err.Error(), CommitIdentityKey) || strings.Contains(err.Error(), "Private") {
			t.Errorf("write %#v: %v", bad, err)
		}
	}
	check(local)
	if _, err := DeleteKey(project, CommitIdentityKey); err != nil {
		t.Fatal(err)
	}
	check(user)
	if data, err := os.ReadFile(FilePath(project)); err != nil || strings.Contains(string(data), CommitIdentityKey) {
		t.Fatalf("unset persisted an override: %s %v", data, err)
	}
}

func TestCommitIdentityWire(t *testing.T) {
	if _, err := ParseCommitIdentity("\xff <x@y>"); err == nil {
		t.Fatal("accepted invalid UTF-8")
	}
	var id CommitIdentity
	if err := json.Unmarshal([]byte(`"Team Bot <bot@example.invalid>"`), &id); err != nil {
		t.Fatal(err)
	}
	if id.Name() != "Team Bot" || id.Email() != "bot@example.invalid" {
		t.Fatalf("wrong pair: %v", id)
	}
	var roundTrip string
	raw, err := json.Marshal(id)
	if err != nil || json.Unmarshal(raw, &roundTrip) != nil || roundTrip != id.String() {
		t.Fatalf("bad scalar: %s %v", raw, err)
	}
}
