package reviewadapter

import (
	"encoding/json"
	"reflect"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/sourcefile"
)

func TestCodeFileAliasesSourceFile(t *testing.T) {
	if got, want := reflect.TypeOf(CodeFile{}), reflect.TypeOf(sourcefile.File{}); got != want {
		t.Fatalf("CodeFile type = %v, want %v", got, want)
	}

	got, err := json.Marshal(CodeFile{Path: "a", Content: "b"})
	if err != nil {
		t.Fatalf("Marshal(CodeFile): %v", err)
	}
	const want = `{"path":"a","content":"b"}`
	if string(got) != want {
		t.Fatalf("Marshal(CodeFile) = %s, want %s", got, want)
	}
}
