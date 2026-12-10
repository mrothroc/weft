//go:build darwin || linux

package processtest

import (
	"os"
	"testing"
)

func settingsWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}
