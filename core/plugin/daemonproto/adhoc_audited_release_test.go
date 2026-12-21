package daemonproto

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestAdhocAuditedReleaseContract(t *testing.T) {
	raw, err := os.ReadFile("testdata/adhoc_audited_release.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := DecodeAdhocAuditedReleaseCommand(raw)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(c)
	var compact bytes.Buffer
	if err != nil || json.Compact(&compact, raw) != nil || !bytes.Equal(encoded, compact.Bytes()) {
		t.Fatalf("wire drift: %s %v", encoded, err)
	}
	for _, bad := range []string{`"extra":1,"operator":"uid:501"`, `"operator":"uid:501","operator":"uid:501"`, `"operator":"uid:-1"`, `"operator":null`, `"missing":"uid:501"`} {
		if _, err := DecodeAdhocAuditedReleaseCommand([]byte(strings.Replace(string(raw), `"operator":"uid:501"`, bad, 1))); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
