package maintenance

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestProjectCensusReviewedImplementation(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("census source location unavailable")
	}
	directory := filepath.Join(filepath.Dir(file), "internal/projectcensus")
	files, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.New()
	for _, entry := range files {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = sum.Write([]byte(name + "\x00"))
		_, _ = sum.Write(raw)
		_, _ = sum.Write([]byte{0})
	}
	if actual := hex.EncodeToString(sum.Sum(nil)); actual != projectCensusImplementationDigest {
		t.Fatalf("reviewed census implementation changed: got %s, want %s", actual, projectCensusImplementationDigest)
	}
}
