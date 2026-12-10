package codereview

import (
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/sourcefile"
)

func TestFileAliasesSourceFile(t *testing.T) {
	if got, want := reflect.TypeOf(File{}), reflect.TypeOf(sourcefile.File{}); got != want {
		t.Fatalf("File type = %v, want %v", got, want)
	}

	got, err := json.Marshal(File{Path: "a", Content: "b"})
	if err != nil {
		t.Fatalf("Marshal(File): %v", err)
	}
	const want = `{"path":"a","content":"b"}`
	if string(got) != want {
		t.Fatalf("Marshal(File) = %s, want %s", got, want)
	}
}
