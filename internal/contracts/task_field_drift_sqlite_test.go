package contracts

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// encoding/json promotes the fields of an untagged embedded struct into the
// outer object, so the inventory must see them as the outer struct's fields.
// A tagged embedded struct stays one named field, and json:"-" is dropped.
func TestGoStructFieldsPromotesEmbeddedStructs(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("task.go", "package fixture\n\n"+
		"type Task struct {\n"+
		"\tID string `json:\"id\"`\n"+
		"\t*Score\n"+
		"\tNamed Inner `json:\"named\"`\n"+
		"\tHidden Inner `json:\"-\"`\n"+
		"\tDerived string `json:\"derived,omitempty\"`\n"+
		"}\n")
	write("score.go", "package fixture\n\n"+
		"type Factors struct {\n\tValue int `json:\"value\"`\n}\n\n"+
		"type Score struct {\n\tFactors\n\tBy string `json:\"by\"`\n}\n\n"+
		"type Inner struct {\n\tDeep string `json:\"deep\"`\n}\n")

	fields, err := goStructFields(filepath.Join(dir, "task.go"), "Task")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, field := range fields {
		got = append(got, field.JSONName)
	}
	sort.Strings(got)
	if want := []string{"by", "derived", "id", "named", "value"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Task JSON fields = %v, want %v", got, want)
	}
}

// The SQLite schema composes table DDL from Go string constants that can
// span files and multi-line CHECK expressions. The drift guard must read the
// same columns the database gets, never parse a constraint line as a column.
func TestSQLiteTableColumnsFollowsConcatenatedConstants(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("schema.go", "package fixture\n\n"+
		"const widgetTable = `(\n"+
		"    id    TEXT PRIMARY KEY,\n"+
		"    -- a comment, not a column\n"+
		"    name  TEXT NOT NULL CHECK(trim(name) <> ''),\n"+
		"    ` + widgetExtra + `,\n"+
		"    CHECK(id <> name)\n"+
		")`\n\n"+
		"var schema = `\n"+
		"CREATE TABLE IF NOT EXISTS widgets `+widgetTable+`;\n"+
		"CREATE TABLE IF NOT EXISTS gadgets (\n"+
		"    id TEXT PRIMARY KEY,\n"+
		"    size INTEGER\n"+
		");\n"+
		"`\n")
	write("extra.go", "package fixture\n\n"+
		"const (\n"+
		"\twidgetScore = \"score INTEGER\"\n"+
		"\twidgetNote  = `note TEXT CHECK(\n"+
		"\t\t(score IS NULL AND note IS NULL)\n"+
		"\t\tOR (score IS NOT NULL\n"+
		"\t\t\tAND note IS NOT NULL)\n"+
		"\t)`\n"+
		"\twidgetExtra = widgetScore + \",\\n\" + widgetNote\n"+
		")\n")
	write("extra_test.go", "package fixture\n\nconst widgetExtra = \"decoy INTEGER\"\n")

	for table, want := range map[string][]string{
		"widgets": {"id", "name", "note", "score"},
		"gadgets": {"id", "size"},
	} {
		got, err := sqliteTableColumns(filepath.Join(dir, "schema.go"), table)
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		names := make([]string, 0, len(got))
		for name := range got {
			names = append(names, name)
		}
		sort.Strings(names)
		if !reflect.DeepEqual(names, want) {
			t.Errorf("%s columns = %v, want %v", table, names, want)
		}
	}
}
