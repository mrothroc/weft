package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// hex16 matches the canonical model.GenerateID() output: 16 lowercase hex chars.
var hex16 = regexp.MustCompile(`^[0-9a-f]{16}$`)

// TestEntityStore_CreateEntity_GeneratesHexID pins the ID-generation fix:
// CreateEntity must mint IDs via model.GenerateID() (random 16-char hex),
// matching every sibling sqlite store, rather than the collision-prone
// time.Now().UnixNano() scheme it used previously.
func TestEntityStore_CreateEntity_GeneratesHexID(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", []string{"color"}); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}

	id, err := es.CreateEntity(ctx, "widget", map[string]any{"color": "red"})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	if !hex16.MatchString(id) {
		t.Fatalf("CreateEntity id = %q; want 16-char lowercase hex (model.GenerateID format)", id)
	}

	// Round-trip: the stored row is addressable by the returned id and
	// carries the id back inside the data payload.
	got, err := es.GetEntity(ctx, "widget", id)
	if err != nil {
		t.Fatalf("GetEntity(%q): %v", id, err)
	}
	if got["id"] != id {
		t.Fatalf("GetEntity data id = %v; want %q", got["id"], id)
	}
	if got["color"] != "red" {
		t.Fatalf("GetEntity color = %v; want red", got["color"])
	}
}

// TestEntityStore_CreateEntity_DistinctIDs guards against the UnixNano
// collision risk: two rapid creates must yield distinct IDs.
func TestEntityStore_CreateEntity_DistinctIDs(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}

	const n = 50
	seen := make(map[string]bool, n)
	for i := 0; i < n; i++ {
		id, err := es.CreateEntity(ctx, "widget", map[string]any{})
		if err != nil {
			t.Fatalf("CreateEntity #%d: %v", i, err)
		}
		if seen[id] {
			t.Fatalf("duplicate id generated: %q", id)
		}
		seen[id] = true
	}
}

func TestEntityStore_PopulatesIndexColumns(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", []string{"color"}); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}

	id, err := es.CreateEntity(ctx, "widget", map[string]any{"color": "red"})
	if err != nil {
		t.Fatalf("CreateEntity with color: %v", err)
	}

	var color string
	if err := store.db.QueryRowContext(ctx, "SELECT color FROM entity_widget WHERE id = ?", id).Scan(&color); err != nil {
		t.Fatalf("query indexed color after create: %v", err)
	}
	if color != "red" {
		t.Fatalf("indexed color after create = %q, want red", color)
	}

	if err := es.UpdateEntity(ctx, "widget", id, map[string]any{"color": "blue"}); err != nil {
		t.Fatalf("UpdateEntity color: %v", err)
	}
	if err := store.db.QueryRowContext(ctx, "SELECT color FROM entity_widget WHERE id = ?", id).Scan(&color); err != nil {
		t.Fatalf("query indexed color after update: %v", err)
	}
	if color != "blue" {
		t.Fatalf("indexed color after update = %q, want blue", color)
	}

	absentID, err := es.CreateEntity(ctx, "widget", map[string]any{"shape": "round"})
	if err != nil {
		t.Fatalf("CreateEntity without color: %v", err)
	}
	var absentColor sql.NullString
	if err := store.db.QueryRowContext(ctx, "SELECT color FROM entity_widget WHERE id = ?", absentID).Scan(&absentColor); err != nil {
		t.Fatalf("query indexed color for absent field: %v", err)
	}
	if absentColor.Valid {
		t.Fatalf("indexed color for absent field = %q, want NULL", absentColor.String)
	}
}

func TestEntityStore_jsonPath_ControlCharFieldName(t *testing.T) {
	if got, want := jsonPath("a\x1fb"), `$."a\u001fb"`; got != want {
		t.Fatalf("jsonPath control char = %q, want %q", got, want)
	}
	if got, want := jsonPath(`na"me`), `$."na\"me"`; got != want {
		t.Fatalf("jsonPath quote = %q, want %q", got, want)
	}

	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	field := "a\x1fb"
	if err := es.EnsureEntity(ctx, "widget", []string{field}); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}

	id, err := es.CreateEntity(ctx, "widget", map[string]any{field: "needle"})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	query := fmt.Sprintf("SELECT %s FROM entity_widget WHERE id = ?", quoteIdent(sanitizeColumn(field)))
	var indexed sql.NullString
	if err := store.db.QueryRowContext(ctx, query, id).Scan(&indexed); err != nil {
		t.Fatalf("query indexed control-char field: %v", err)
	}
	if !indexed.Valid || indexed.String != "needle" {
		t.Fatalf("indexed control-char field = %v/%q, want needle", indexed.Valid, indexed.String)
	}

	got := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Fields: map[string]any{field: "needle"}})
	if !equalStringSlice(got, []string{id}) {
		t.Fatalf("ListEntities control-char filter ids = %v, want %v", got, []string{id})
	}
}

func TestEntityStore_ListEntities_SpecialCharFieldFilterAndSort(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}

	idsByValue := make(map[string]string)
	for _, value := range []string{"b", "x", "a"} {
		id, err := es.CreateEntity(ctx, "widget", map[string]any{"my-field": value})
		if err != nil {
			t.Fatalf("CreateEntity(%q): %v", value, err)
		}
		idsByValue[value] = id
	}

	filtered, err := es.ListEntities(ctx, "widget", storage.EntityFilter{Fields: map[string]any{"my-field": "x"}})
	if err != nil {
		t.Fatalf("ListEntities filter: %v", err)
	}
	if got := idsFromEntities(t, filtered); !equalStringSlice(got, []string{idsByValue["x"]}) {
		t.Fatalf("ListEntities my-field filter ids = %v, want %v", got, []string{idsByValue["x"]})
	}

	sorted, err := es.ListEntities(ctx, "widget", storage.EntityFilter{SortBy: "my-field"})
	if err != nil {
		t.Fatalf("ListEntities sort: %v", err)
	}
	want := []string{idsByValue["a"], idsByValue["b"], idsByValue["x"]}
	if got := idsFromEntities(t, sorted); !equalStringSlice(got, want) {
		t.Fatalf("ListEntities my-field sort ids = %v, want %v", got, want)
	}
}

func TestEntityStore_ListEntities_DeterministicFieldOrder(t *testing.T) {
	es := NewEntityStore(nil, nil)
	fields := map[string]any{"b": 2, "a": 1, "c": 3}

	where1, args1 := es.entityFilterWhere("widget", fields)
	where2, args2 := es.entityFilterWhere("widget", fields)

	if where1 != where2 || !reflect.DeepEqual(args1, args2) {
		t.Fatalf("entity filter construction is not deterministic: (%q, %#v) vs (%q, %#v)", where1, args1, where2, args2)
	}
	wantWhere := "json_extract(data, ?) = ? AND json_extract(data, ?) = ? AND json_extract(data, ?) = ?"
	wantArgs := []any{jsonPath("a"), 1, jsonPath("b"), 2, jsonPath("c"), 3}
	if where1 != wantWhere || !reflect.DeepEqual(args1, wantArgs) {
		t.Fatalf("entity filter construction = (%q, %#v), want (%q, %#v)", where1, args1, wantWhere, wantArgs)
	}
}

func TestEntityStore_ListEntities_CreatedUpdatedFilterAndSort(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	oldID, err := es.CreateEntity(ctx, "widget", map[string]any{"name": "old"})
	if err != nil {
		t.Fatalf("CreateEntity old: %v", err)
	}
	newID, err := es.CreateEntity(ctx, "widget", map[string]any{"name": "new"})
	if err != nil {
		t.Fatalf("CreateEntity new: %v", err)
	}

	oldCreated := formatTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	newCreated := formatTime(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	oldUpdated := formatTime(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC))
	newUpdated := formatTime(time.Date(2026, 1, 4, 0, 0, 0, 0, time.UTC))
	if _, err := store.db.ExecContext(ctx, "UPDATE entity_widget SET created_at = ?, updated_at = ? WHERE id = ?", oldCreated, oldUpdated, oldID); err != nil {
		t.Fatalf("update old timestamps: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, "UPDATE entity_widget SET created_at = ?, updated_at = ? WHERE id = ?", newCreated, newUpdated, newID); err != nil {
		t.Fatalf("update new timestamps: %v", err)
	}

	filtered := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Fields: map[string]any{"created_at": newCreated}})
	if !equalStringSlice(filtered, []string{newID}) {
		t.Fatalf("ListEntities created_at filter ids = %v, want %v", filtered, []string{newID})
	}

	sorted := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{SortBy: "updated_at"})
	if !equalStringSlice(sorted, []string{oldID, newID}) {
		t.Fatalf("ListEntities updated_at sort ids = %v, want %v", sorted, []string{oldID, newID})
	}
}

func TestEntityStore_GetAndListEntities_ReturnLifecycleColumns(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	id, err := es.CreateEntity(ctx, "widget", map[string]any{"name": "tracked"})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	createdAt := formatTime(time.Date(2026, 3, 1, 2, 3, 4, 5, time.UTC))
	updatedAt := formatTime(time.Date(2026, 3, 2, 2, 3, 4, 5, time.UTC))
	if _, err := store.db.ExecContext(ctx, "UPDATE entity_widget SET created_at = ?, updated_at = ? WHERE id = ?", createdAt, updatedAt, id); err != nil {
		t.Fatalf("update timestamps: %v", err)
	}

	got, err := es.GetEntity(ctx, "widget", id)
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	if got["created_at"] != createdAt || got["updated_at"] != updatedAt {
		t.Fatalf("GetEntity timestamps = created_at:%v updated_at:%v, want %q/%q", got["created_at"], got["updated_at"], createdAt, updatedAt)
	}

	listed, err := es.ListEntities(ctx, "widget", storage.EntityFilter{Fields: map[string]any{"id": id}})
	if err != nil {
		t.Fatalf("ListEntities: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("ListEntities returned %d rows, want 1", len(listed))
	}
	if listed[0]["created_at"] != createdAt || listed[0]["updated_at"] != updatedAt {
		t.Fatalf("ListEntities timestamps = created_at:%v updated_at:%v, want %q/%q", listed[0]["created_at"], listed[0]["updated_at"], createdAt, updatedAt)
	}
}

func TestEntityStore_GetAndListEntities_ReturnPrimaryKeyID(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	id, err := es.CreateEntity(ctx, "widget", map[string]any{"name": "tracked"})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	if _, err := store.db.ExecContext(ctx, `UPDATE entity_widget SET data = json_set(data, '$.id', 'tampered') WHERE id = ?`, id); err != nil {
		t.Fatalf("tamper JSON id: %v", err)
	}

	got, err := es.GetEntity(ctx, "widget", id)
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	if got["id"] != id {
		t.Fatalf("GetEntity id = %v, want primary key %q", got["id"], id)
	}

	listed, err := es.ListEntities(ctx, "widget", storage.EntityFilter{Fields: map[string]any{"id": id}})
	if err != nil {
		t.Fatalf("ListEntities: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("ListEntities returned %d rows, want 1", len(listed))
	}
	if listed[0]["id"] != id {
		t.Fatalf("ListEntities id = %v, want primary key %q", listed[0]["id"], id)
	}
}

func TestEntityStore_ListEntities_FilterByRealIDColumn(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	targetID, err := es.CreateEntity(ctx, "widget", map[string]any{"name": "target"})
	if err != nil {
		t.Fatalf("CreateEntity target: %v", err)
	}
	otherID, err := es.CreateEntity(ctx, "widget", map[string]any{"name": "other"})
	if err != nil {
		t.Fatalf("CreateEntity other: %v", err)
	}

	if _, err := store.db.ExecContext(ctx, `UPDATE entity_widget SET data = ? WHERE id = ?`, `{"name":"target"}`, targetID); err != nil {
		t.Fatalf("remove target id from JSON: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE entity_widget SET data = ? WHERE id = ?`, `{"name":"other"}`, otherID); err != nil {
		t.Fatalf("remove other id from JSON: %v", err)
	}

	got, err := es.ListEntities(ctx, "widget", storage.EntityFilter{Fields: map[string]any{"id": targetID}})
	if err != nil {
		t.Fatalf("ListEntities id filter: %v", err)
	}
	if len(got) != 1 || got[0]["name"] != "target" {
		t.Fatalf("ListEntities id filter returned %#v, want target row", got)
	}
}

func TestEntityStore_ListEntities_InjectionSafeFieldName(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	field := `a"b'c`
	matchingID, err := es.CreateEntity(ctx, "widget", map[string]any{field: "needle"})
	if err != nil {
		t.Fatalf("CreateEntity matching: %v", err)
	}
	if _, err := es.CreateEntity(ctx, "widget", map[string]any{"other": "needle"}); err != nil {
		t.Fatalf("CreateEntity other: %v", err)
	}

	matching, err := es.ListEntities(ctx, "widget", storage.EntityFilter{Fields: map[string]any{field: "needle"}})
	if err != nil {
		t.Fatalf("ListEntities matching injection-shaped field: %v", err)
	}
	if got := idsFromEntities(t, matching); !equalStringSlice(got, []string{matchingID}) {
		t.Fatalf("ListEntities injection-shaped field ids = %v, want %v", got, []string{matchingID})
	}

	none, err := es.ListEntities(ctx, "widget", storage.EntityFilter{Fields: map[string]any{field: "missing"}})
	if err != nil {
		t.Fatalf("ListEntities nonmatching injection-shaped field: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("ListEntities injection-shaped field nonmatch returned %d rows, want 0", len(none))
	}
}

func TestEntityStore_ListEntities_IndexedFieldUsesIndex(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", []string{"color"}); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	if _, err := es.CreateEntity(ctx, "widget", map[string]any{"color": "red", "shape": "round"}); err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	indexedPlan := explainQueryPlan(t, store.db, "EXPLAIN QUERY PLAN SELECT data FROM entity_widget WHERE color = ?", "red")
	if !strings.Contains(indexedPlan, "USING INDEX") {
		t.Fatalf("indexed color plan = %q, want USING INDEX", indexedPlan)
	}

	jsonPlan := explainQueryPlan(t, store.db, `EXPLAIN QUERY PLAN SELECT data FROM entity_widget WHERE json_extract(data, ?) = ?`, `$."shape"`, "round")
	if !strings.Contains(jsonPlan, "SCAN") {
		t.Fatalf("non-indexed json_extract plan = %q, want SCAN", jsonPlan)
	}
}

func TestEntityStore_EnsureEntity_MigratesAddedIndexColumn(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity without index: %v", err)
	}
	redID, err := es.CreateEntity(ctx, "widget", map[string]any{"color": "red"})
	if err != nil {
		t.Fatalf("CreateEntity red: %v", err)
	}
	blueID, err := es.CreateEntity(ctx, "widget", map[string]any{"color": "blue"})
	if err != nil {
		t.Fatalf("CreateEntity blue: %v", err)
	}

	if err := es.EnsureEntity(ctx, "widget", []string{"color"}); err != nil {
		t.Fatalf("EnsureEntity with added index: %v", err)
	}
	if !tableHasColumn(ctx, t, store.db, "entity_widget", "color") {
		t.Fatalf("entity_widget.color column missing after EnsureEntity migration")
	}

	gotColors := queryEntityColumnValues(ctx, t, store.db, "color")
	if gotColors[redID] != "red" || gotColors[blueID] != "blue" {
		t.Fatalf("backfilled colors = %v, want red=%q blue=%q", gotColors, redID, blueID)
	}

	got := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Fields: map[string]any{"color": "red"}})
	if !equalStringSlice(got, []string{redID}) {
		t.Fatalf("ListEntities indexed color after migration ids = %v, want %v", got, []string{redID})
	}
}

func TestEntityStore_EnsureEntity_MigratesTextIndexColumnToNoAffinity(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	now := formatTime(time.Now())
	if _, err := store.db.ExecContext(ctx, `
CREATE TABLE entity_widget (
	id TEXT PRIMARY KEY,
	data TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	value TEXT
)`); err != nil {
		t.Fatalf("create old-style entity table: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO entity_widget (id, data, created_at, updated_at, value) VALUES (?, ?, ?, ?, json_extract(?, ?))`,
		"old-row", `{"value":7}`, now, now, `{"value":7}`, jsonPath("value")); err != nil {
		t.Fatalf("insert old-style entity row: %v", err)
	}
	createIndexSQL := fmt.Sprintf("CREATE INDEX %s ON entity_widget(value)", quoteIdent(entityIndexName("widget", "value")))
	if _, err := store.db.ExecContext(ctx, createIndexSQL); err != nil {
		t.Fatalf("create old-style index: %v", err)
	}
	if got := tableColumnDeclaredType(ctx, t, store.db, "entity_widget", "value"); !strings.EqualFold(got, "TEXT") {
		t.Fatalf("old-style value column type = %q, want TEXT", got)
	}

	if err := es.EnsureEntity(ctx, "widget", []string{"value"}); err != nil {
		t.Fatalf("EnsureEntity migration: %v", err)
	}
	if got := tableColumnDeclaredType(ctx, t, store.db, "entity_widget", "value"); got != "" {
		t.Fatalf("migrated value column type = %q, want empty no-affinity type", got)
	}

	var valueType string
	var value int64
	if err := store.db.QueryRowContext(ctx, `SELECT typeof(value), value FROM entity_widget WHERE id = ?`, "old-row").Scan(&valueType, &value); err != nil {
		t.Fatalf("query migrated value: %v", err)
	}
	if valueType != "integer" || value != 7 {
		t.Fatalf("migrated value = typeof %q value %d, want integer 7", valueType, value)
	}

	got := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Fields: map[string]any{"value": float64(7)}})
	if !equalStringSlice(got, []string{"old-row"}) {
		t.Fatalf("ListEntities float64 numeric filter after migration ids = %v, want [old-row]", got)
	}
}

func TestEntityStore_EnsureEntity_RejectsCollisionAndReserved(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget_collision", []string{"color", "color"}); err == nil {
		t.Fatalf("EnsureEntity accepted colliding indexes")
	}
	if err := es.EnsureEntity(ctx, "widget_reserved", []string{"id"}); err == nil {
		t.Fatalf("EnsureEntity accepted reserved indexed column")
	}
}

func TestSanitize_Injective(t *testing.T) {
	inputs := []string{
		"my-type", "my_type",
		"a-b", "a_b", "a.b", "a b", "a/b", "a\x1fb",
		"café", "résumé",
		"created_at", "updated_at", "id", "data",
	}

	for name, sanitize := range map[string]func(string) string{
		"table":  sanitizeTable,
		"column": sanitizeColumn,
	} {
		seen := make(map[string]string, len(inputs))
		for _, input := range inputs {
			output := sanitize(input)
			if previous, ok := seen[output]; ok && previous != input {
				t.Fatalf("sanitize %s collision: %q and %q both encode as %q", name, previous, input, output)
			}
			seen[output] = input
		}
	}

	if sanitizeTable("my-type") == sanitizeTable("my_type") {
		t.Fatal("sanitizeTable encoded my-type and my_type identically")
	}
	if sanitizeColumn("my-type") == sanitizeColumn("my_type") {
		t.Fatal("sanitizeColumn encoded my-type and my_type identically")
	}
	if sanitizeColumn("a-b") == sanitizeColumn("a_b") {
		t.Fatal("sanitizeColumn encoded a-b and a_b identically")
	}
}

func TestEntityIndexName_Injective(t *testing.T) {
	if entityIndexName("a", "b_c") == entityIndexName("a_b", "c") {
		t.Fatal("entityIndexName collided for (a, b_c) and (a_b, c)")
	}

	pairs := []struct {
		entityType string
		field      string
	}{
		{entityType: "a", field: "b_c"},
		{entityType: "a_b", field: "c"},
		{entityType: "a_b_c", field: ""},
		{entityType: "a", field: "b_c"},
	}
	seenPairs := make(map[[2]string]bool)
	seenNames := make(map[string][2]string)
	for _, pair := range pairs {
		key := [2]string{pair.entityType, pair.field}
		if seenPairs[key] {
			continue
		}
		seenPairs[key] = true
		name := entityIndexName(pair.entityType, pair.field)
		if previous, ok := seenNames[name]; ok {
			t.Fatalf("entityIndexName collision: %v and %v both encode as %q", previous, key, name)
		}
		seenNames[name] = key
	}
}

func TestEntityStore_PreviouslyCollidingTypesAndFieldsNowDistinct(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	for _, entityType := range []string{"my-type", "my_type"} {
		if err := es.EnsureEntity(ctx, entityType, nil); err != nil {
			t.Fatalf("EnsureEntity(%q): %v", entityType, err)
		}
		if _, err := es.CreateEntity(ctx, entityType, map[string]any{"source": entityType}); err != nil {
			t.Fatalf("CreateEntity(%q): %v", entityType, err)
		}
	}
	for _, entityType := range []string{"my-type", "my_type"} {
		items, err := es.ListEntities(ctx, entityType, storage.EntityFilter{})
		if err != nil {
			t.Fatalf("ListEntities(%q): %v", entityType, err)
		}
		if len(items) != 1 || items[0]["source"] != entityType {
			t.Fatalf("ListEntities(%q) = %#v, want only its own row", entityType, items)
		}
	}

	if err := es.EnsureEntity(ctx, "widget", []string{"a-b", "a_b"}); err != nil {
		t.Fatalf("EnsureEntity distinct formerly-colliding fields: %v", err)
	}
	id, err := es.CreateEntity(ctx, "widget", map[string]any{"a-b": "dash", "a_b": "underscore"})
	if err != nil {
		t.Fatalf("CreateEntity with distinct formerly-colliding fields: %v", err)
	}
	if sanitizeColumn("a-b") == sanitizeColumn("a_b") {
		t.Fatal("encoded columns for a-b and a_b are identical")
	}
	for field, value := range map[string]any{"a-b": "dash", "a_b": "underscore"} {
		got := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Fields: map[string]any{field: value}})
		if !equalStringSlice(got, []string{id}) {
			t.Fatalf("ListEntities %q filter ids = %v, want %v", field, got, []string{id})
		}
	}
}

func TestEntityStore_EnsureEntity_ReservedWordAndDigitLeadingIndex(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", []string{"order", "2fa"}); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	id, err := es.CreateEntity(ctx, "widget", map[string]any{"order": "first", "2fa": "enabled"})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	for _, tc := range []struct {
		field string
		value string
	}{
		{field: "order", value: "first"},
		{field: "2fa", value: "enabled"},
	} {
		got := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Fields: map[string]any{tc.field: tc.value}})
		if !equalStringSlice(got, []string{id}) {
			t.Fatalf("ListEntities %s filter ids = %v, want %v", tc.field, got, []string{id})
		}
	}
}

func TestEntityStore_IndexedNumericFilter_Float64Arg(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", []string{"value"}); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	intID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "int", "value": 7})
	if err != nil {
		t.Fatalf("CreateEntity int: %v", err)
	}
	realID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "real", "value": 7.5})
	if err != nil {
		t.Fatalf("CreateEntity real: %v", err)
	}
	stringID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "string", "value": "same"})
	if err != nil {
		t.Fatalf("CreateEntity string: %v", err)
	}
	boolID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "bool", "value": true})
	if err != nil {
		t.Fatalf("CreateEntity bool: %v", err)
	}

	assertIDsForValue := func(name string, value any, want []string) {
		t.Helper()
		got := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Fields: map[string]any{"value": value}})
		if !equalStringSlice(got, want) {
			t.Fatalf("%s filter ids = %v, want %v", name, got, want)
		}
	}
	assertIDsForValue("float64 whole number", float64(7), []string{intID})
	assertIDsForValue("float64 real", float64(7.5), []string{realID})
	assertIDsForValue("string", "same", []string{stringID})
	assertIDsForValue("bool", true, []string{boolID})
}

func TestEntityStore_IndexedValueParity_InsertVsBackfill(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity without indexes: %v", err)
	}
	beforeStringID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "string", "value": "same"})
	if err != nil {
		t.Fatalf("CreateEntity before string: %v", err)
	}
	beforeNumberID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "number", "value": 7})
	if err != nil {
		t.Fatalf("CreateEntity before number: %v", err)
	}
	beforeBoolID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "bool", "value": true})
	if err != nil {
		t.Fatalf("CreateEntity before bool: %v", err)
	}
	beforeNullID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "null", "value": nil})
	if err != nil {
		t.Fatalf("CreateEntity before null: %v", err)
	}

	if err := es.EnsureEntity(ctx, "widget", []string{"value"}); err != nil {
		t.Fatalf("EnsureEntity with value index: %v", err)
	}
	afterStringID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "string", "value": "same"})
	if err != nil {
		t.Fatalf("CreateEntity after string: %v", err)
	}
	afterNumberID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "number", "value": 7})
	if err != nil {
		t.Fatalf("CreateEntity after number: %v", err)
	}
	afterBoolID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "bool", "value": true})
	if err != nil {
		t.Fatalf("CreateEntity after bool: %v", err)
	}
	afterNullID, err := es.CreateEntity(ctx, "widget", map[string]any{"kind": "null", "value": nil})
	if err != nil {
		t.Fatalf("CreateEntity after null: %v", err)
	}

	assertIDsForFilter := func(name string, value any, want []string) {
		t.Helper()
		got := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Fields: map[string]any{"value": value}})
		sort.Strings(got)
		sort.Strings(want)
		if !equalStringSlice(got, want) {
			t.Fatalf("%s filter ids = %v, want %v", name, got, want)
		}
	}
	assertIDsForFilter("string", "same", []string{beforeStringID, afterStringID})
	assertIDsForFilter("number", 7, []string{beforeNumberID, afterNumberID})
	assertIDsForFilter("bool", true, []string{beforeBoolID, afterBoolID})

	var nullIDs []string
	rows, err := store.db.QueryContext(ctx, "SELECT id FROM entity_widget WHERE value IS NULL")
	if err != nil {
		t.Fatalf("query null indexed values: %v", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan null indexed id: %v", err)
		}
		nullIDs = append(nullIDs, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate null indexed ids: %v", err)
	}
	sort.Strings(nullIDs)
	wantNull := []string{beforeNullID, afterNullID}
	sort.Strings(wantNull)
	if !equalStringSlice(nullIDs, wantNull) {
		t.Fatalf("NULL indexed ids = %v, want %v", nullIDs, wantNull)
	}
}

// TestEntityStore_UpdateEntity_AtomicConcurrent pins the transactional
// read-modify-write: N goroutines concurrently add a DISTINCT field each to the
// same entity. Because every UpdateEntity reads the current JSON, merges its one
// field, and writes back, a non-transactional RMW loses updates — a writer whose
// read predates a peer's commit clobbers that peer's field on write, so only a
// fraction of the N fields survive. Wrapping the read and the write in one
// transaction (with the store's single connection) fully serializes the RMW, so
// ALL N fields must accumulate. Asserting the exact count makes the lost-update
// defect deterministic to catch: the non-transactional variant reliably drops
// the large majority of fields, while the fixed variant preserves every one.
func TestEntityStore_UpdateEntity_AtomicConcurrent(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	id, err := es.CreateEntity(ctx, "widget", map[string]any{})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	const n = 100
	fieldName := func(i int) string { return fmt.Sprintf("f%03d", i) }

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := es.UpdateEntity(ctx, "widget", id, map[string]any{fieldName(i): "1"}); err != nil {
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("UpdateEntity: %v", err)
	}

	got, err := es.GetEntity(ctx, "widget", id)
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	present := 0
	for i := 0; i < n; i++ {
		if _, ok := got[fieldName(i)]; ok {
			present++
		}
	}
	if present != n {
		t.Fatalf("accumulated fields = %d, want %d; missing fields mean UpdateEntity lost concurrent updates (non-atomic RMW)", present, n)
	}
}

func TestEntityStore_UpdateEntity_SerializedByMaxOpenConns(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if got := store.db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("UpdateEntity lost-update safety relies on MaxOpenConns == 1; got %d. Relaxing this invariant requires BEGIN IMMEDIATE or CAS with retry; see the UpdateEntity doc comment", got)
	}

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	id, err := es.CreateEntity(ctx, "widget", map[string]any{})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	const n = 64
	fieldName := func(i int) string { return fmt.Sprintf("f%03d", i) }

	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := es.UpdateEntity(ctx, "widget", id, map[string]any{fieldName(i): "1"}); err != nil {
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatalf("UpdateEntity: %v", err)
	}

	got, err := es.GetEntity(ctx, "widget", id)
	if err != nil {
		t.Fatalf("GetEntity: %v", err)
	}
	present := 0
	for i := 0; i < n; i++ {
		if _, ok := got[fieldName(i)]; ok {
			present++
		}
	}
	if present != n {
		t.Fatalf("accumulated fields = %d, want %d; missing fields mean UpdateEntity lost concurrent updates because the MaxOpenConns serialization invariant is broken", present, n)
	}
}

func TestEntityStore_TimestampsFixedWidth(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}
	id, err := es.CreateEntity(ctx, "widget", map[string]any{})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}

	var createdAt, updatedAt string
	if err := store.db.QueryRowContext(ctx, "SELECT created_at, updated_at FROM entity_widget WHERE id = ?", id).Scan(&createdAt, &updatedAt); err != nil {
		t.Fatalf("query timestamps: %v", err)
	}

	const fixedWidthLen = len("2006-01-02T15:04:05.000000000Z")
	fixedWidthUTC := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{9}Z$`)
	for name, got := range map[string]string{
		"created_at": createdAt,
		"updated_at": updatedAt,
	} {
		if len(got) != fixedWidthLen {
			t.Fatalf("%s length = %d for %q, want %d", name, len(got), got, fixedWidthLen)
		}
		if !fixedWidthUTC.MatchString(got) {
			t.Fatalf("%s = %q, want fixed-width RFC3339 nano UTC", name, got)
		}
	}
}

func TestEntityStore_ExportsOnMutation(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := New(dbPath, tmpDir, true)
	if err != nil {
		t.Fatalf("New(%q): %v", dbPath, err)
	}
	t.Cleanup(func() { _ = store.Close() })

	es := NewEntityStore(store.db, store)
	ctx := context.Background()
	entityType := "exported_widget"
	if err := es.EnsureEntity(ctx, entityType, nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}

	id, err := es.CreateEntity(ctx, entityType, map[string]any{"name": "alpha"})
	if err != nil {
		t.Fatalf("CreateEntity: %v", err)
	}
	exportPath := filepath.Join(tmpDir, ".weft", entityType, id+".json")
	exported := readExportedEntity(t, exportPath)
	if exported["id"] != id || exported["name"] != "alpha" {
		t.Fatalf("export after create = %#v, want id %q name alpha", exported, id)
	}

	if err := es.UpdateEntity(ctx, entityType, id, map[string]any{"name": "beta", "ready": true}); err != nil {
		t.Fatalf("UpdateEntity: %v", err)
	}
	exported = readExportedEntity(t, exportPath)
	if exported["id"] != id || exported["name"] != "beta" || exported["ready"] != true {
		t.Fatalf("export after update = %#v, want id %q name beta ready true", exported, id)
	}

	if err := es.DeleteEntity(ctx, entityType, id); err != nil {
		t.Fatalf("DeleteEntity: %v", err)
	}
	if _, err := os.Stat(exportPath); !os.IsNotExist(err) {
		t.Fatalf("export after delete stat err = %v, want not exist", err)
	}
}

func TestEntityStore_ListEntities_StablePaginationOnTie(t *testing.T) {
	store := newTestStore(t)
	es := NewEntityStore(store.db, store)
	ctx := context.Background()

	if err := es.EnsureEntity(ctx, "widget", nil); err != nil {
		t.Fatalf("EnsureEntity: %v", err)
	}

	const n = 6
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id, err := es.CreateEntity(ctx, "widget", map[string]any{"grp": "same"})
		if err != nil {
			t.Fatalf("CreateEntity[%d]: %v", i, err)
		}
		ids = append(ids, id)
	}

	tie := time.Date(2026, 2, 2, 3, 4, 5, 0, time.UTC).Format(time.RFC3339)
	if _, err := store.db.ExecContext(ctx, "UPDATE entity_widget SET created_at = ?", tie); err != nil {
		t.Fatalf("collapse created_at: %v", err)
	}

	wantDesc := append([]string(nil), ids...)
	sort.Sort(sort.Reverse(sort.StringSlice(wantDesc)))
	wantAsc := append([]string(nil), ids...)
	sort.Strings(wantAsc)

	full1 := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{})
	full2 := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{})
	if !equalStringSlice(full1, wantDesc) {
		t.Fatalf("ListEntities default order = %v, want id-DESC tiebreak %v", full1, wantDesc)
	}
	if !equalStringSlice(full1, full2) {
		t.Fatalf("ListEntities default order not stable across identical calls: %v vs %v", full1, full2)
	}

	var paged []string
	const pageSize = 1
	for off := 0; off < n; off += pageSize {
		page := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Limit: pageSize, Offset: off})
		paged = append(paged, page...)
	}
	if !equalStringSlice(paged, wantDesc) {
		t.Fatalf("paginated ListEntities walk = %v, want %v", paged, wantDesc)
	}

	offsetOnly := listEntityIDsForTest(ctx, t, es, storage.EntityFilter{Offset: pageSize})
	if !equalStringSlice(offsetOnly, wantDesc[pageSize:]) {
		t.Fatalf("offset-only ListEntities = %v, want %v", offsetOnly, wantDesc[pageSize:])
	}

	sortDesc := storage.EntityFilter{SortBy: "grp", SortDesc: true}
	customDesc1 := listEntityIDsForTest(ctx, t, es, sortDesc)
	customDesc2 := listEntityIDsForTest(ctx, t, es, sortDesc)
	if !equalStringSlice(customDesc1, wantDesc) {
		t.Fatalf("ListEntities custom DESC order = %v, want id-DESC tiebreak %v", customDesc1, wantDesc)
	}
	if !equalStringSlice(customDesc1, customDesc2) {
		t.Fatalf("ListEntities custom DESC order not stable across identical calls: %v vs %v", customDesc1, customDesc2)
	}

	sortAsc := storage.EntityFilter{SortBy: "grp", SortDesc: false}
	customAsc1 := listEntityIDsForTest(ctx, t, es, sortAsc)
	customAsc2 := listEntityIDsForTest(ctx, t, es, sortAsc)
	if !equalStringSlice(customAsc1, wantAsc) {
		t.Fatalf("ListEntities custom ASC order = %v, want id-ASC tiebreak %v", customAsc1, wantAsc)
	}
	if !equalStringSlice(customAsc1, customAsc2) {
		t.Fatalf("ListEntities custom ASC order not stable across identical calls: %v vs %v", customAsc1, customAsc2)
	}
}

func listEntityIDsForTest(ctx context.Context, t *testing.T, es *EntityStore, f storage.EntityFilter) []string {
	t.Helper()
	items, err := es.ListEntities(ctx, "widget", f)
	if err != nil {
		t.Fatalf("ListEntities(%+v): %v", f, err)
	}
	ids := make([]string, 0, len(items))
	for i, item := range items {
		id, ok := item["id"].(string)
		if !ok {
			t.Fatalf("ListEntities item[%d] id = %v (%T), want string", i, item["id"], item["id"])
		}
		ids = append(ids, id)
	}
	return ids
}

func idsFromEntities(t *testing.T, items []map[string]any) []string {
	t.Helper()
	ids := make([]string, 0, len(items))
	for i, item := range items {
		id, ok := item["id"].(string)
		if !ok {
			t.Fatalf("entity[%d] id = %v (%T), want string", i, item["id"], item["id"])
		}
		ids = append(ids, id)
	}
	return ids
}

func explainQueryPlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var parts []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan query plan: %v", err)
		}
		parts = append(parts, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate query plan: %v", err)
	}
	return strings.Join(parts, "\n")
}

func tableHasColumn(ctx context.Context, t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		if name == column {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate table_info(%s): %v", table, err)
	}
	return false
}

func tableColumnDeclaredType(ctx context.Context, t *testing.T, db *sql.DB, table, column string) string {
	t.Helper()
	rows, err := db.QueryContext(ctx, fmt.Sprintf("PRAGMA table_info(%s)", table))
	if err != nil {
		t.Fatalf("PRAGMA table_info(%s): %v", table, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		if name == column {
			return typ
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate table_info(%s): %v", table, err)
	}
	t.Fatalf("column %s.%s not found", table, column)
	return ""
}

func readExportedEntity(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read export %s: %v", path, err)
	}
	var exported map[string]any
	if err := json.Unmarshal(data, &exported); err != nil {
		t.Fatalf("unmarshal export %s: %v", path, err)
	}
	return exported
}

func queryEntityColumnValues(ctx context.Context, t *testing.T, db *sql.DB, column string) map[string]string {
	t.Helper()
	rows, err := db.QueryContext(ctx, fmt.Sprintf("SELECT id, %s FROM entity_widget", column))
	if err != nil {
		t.Fatalf("query entity_widget.%s: %v", column, err)
	}
	defer func() { _ = rows.Close() }()

	values := make(map[string]string)
	for rows.Next() {
		var id string
		var value sql.NullString
		if err := rows.Scan(&id, &value); err != nil {
			t.Fatalf("scan entity_widget.%s: %v", column, err)
		}
		if value.Valid {
			values[id] = value.String
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate entity_widget.%s: %v", column, err)
	}
	return values
}
