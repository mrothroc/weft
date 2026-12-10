package weftlocal

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// The three probe surfaces are ordered lists that cannot page in the old
// {"data":[...]}/bare shape: a caller cannot tell a truncated page from a
// complete one. These tests pin the paginated contract using only the handler
// boundary, so they exercise the real storage call path end to end.

type probePagination struct {
	Limit   int  `json:"limit"`
	Offset  int  `json:"offset"`
	Count   int  `json:"count"`
	HasMore bool `json:"has_more"`
}

type probePaginatedItems struct {
	Items      []json.RawMessage `json:"items"`
	Pagination probePagination   `json:"pagination"`
}

// probeItems extracts the ids of the returned page, in order.
func probeItemIDs(t *testing.T, raw []json.RawMessage) []string {
	t.Helper()
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		var row struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(item, &row); err != nil {
			t.Fatalf("unmarshal item: %v", err)
		}
		ids = append(ids, row.ID)
	}
	return ids
}

// newKnowledgePagingPlugin returns a plugin backed by a real temporary SQLite
// store so pagination is proven through the production query path.
func newKnowledgePagingPlugin(t *testing.T) (*Plugin, *sqlite.SQLiteStore) {
	t.Helper()
	tmpDir := t.TempDir()
	st, err := sqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("creating store: %v", err)
	}
	p, err := New("", WithStore(st))
	if err != nil {
		t.Fatalf("creating plugin: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p, st
}

// seedProbeDecisions creates n decisions whose title matches the term "probepage".
func seedProbeDecisions(t *testing.T, st *sqlite.SQLiteStore, n int) {
	t.Helper()
	ctx := context.Background()
	project, err := st.CreateProject(ctx, model.CreateProject{Name: "Pagination probe"})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	for i := 0; i < n; i++ {
		if _, err := st.CreateDecision(ctx, model.CreateDecision{
			ProjectID:    project.ID,
			Title:        fmt.Sprintf("probepage decision %02d", i),
			Description:  "probepage body",
			DecisionType: model.DecisionTypeTechnical,
			Rationale:    fmt.Sprintf("probepage rationale %02d", i),
			DecidedBy:    model.DecidedByAgent,
		}); err != nil {
			t.Fatalf("CreateDecision %d: %v", i, err)
		}
	}
}

// seedProbeHistory inserts n knowledge_history rows for decisionID directly.
// knowledge_history is only writable through one supersession (at most two
// rows per target), which cannot produce a page of rows.
func seedProbeHistory(t *testing.T, st *sqlite.SQLiteStore, decisionID string, n int) {
	t.Helper()
	// Fixed statement with every input bound; the loop only varies bound values.
	for i := 0; i < n; i++ {
		if _, err := st.DB().ExecContext(t.Context(), // #nosec G201 -- constant statement text, all inputs bound
			"INSERT INTO knowledge_history "+
				"(id, decision_id, field_changed, old_value, new_value, changed_by, changed_at) "+
				"VALUES (?, ?, ?, ?, ?, ?, ?)",
			"probepage-hist-"+strconv.Itoa(i), decisionID, "status", "",
			"value-"+strconv.Itoa(i), "agent",
			"2026-08-13T15:02:"+twoDigits(3+i*7)+".120000000Z",
		); err != nil {
			t.Fatalf("insert history %d: %v", i, err)
		}
	}
}

// twoDigits renders a value below 100 as an exactly two-character field so the
// seeded changed_at stays lexically ordered.
func twoDigits(v int) string {
	if v < 10 {
		return "0" + strconv.Itoa(v)
	}
	return strconv.Itoa(v)
}

func TestDecisionsSearchPaginationEnvelope(t *testing.T) {
	ctx := context.Background()
	p, st := newKnowledgePagingPlugin(t)
	seedProbeDecisions(t, st, 3)

	complete, err := p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
		"action": "search", "all_projects": true, "query": "probepage",
	}))
	if err != nil {
		t.Fatalf("decisions search (complete): %v", err)
	}
	var completePage probePaginatedItems
	if err := json.Unmarshal(complete, &completePage); err != nil {
		t.Fatalf("unmarshal complete page: %v (raw: %s)", err, complete)
	}
	completeIDs := probeItemIDs(t, completePage.Items)
	if len(completeIDs) != 3 {
		t.Fatalf("complete page ids = %v, want all 3 seeded decisions", completeIDs)
	}
	if completePage.Pagination.HasMore {
		t.Fatalf("complete page pagination = %+v, want has_more=false", completePage.Pagination)
	}
	if completePage.Pagination.Limit != mcp.DefaultLimit {
		t.Fatalf("default pagination.limit = %d, want %d", completePage.Pagination.Limit, mcp.DefaultLimit)
	}

	truncated, err := p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
		"action": "search", "all_projects": true, "query": "probepage", "limit": 2,
	}))
	if err != nil {
		t.Fatalf("decisions search (truncated): %v", err)
	}
	var truncatedPage probePaginatedItems
	if err := json.Unmarshal(truncated, &truncatedPage); err != nil {
		t.Fatalf("unmarshal truncated page: %v (raw: %s)", err, truncated)
	}
	truncatedIDs := probeItemIDs(t, truncatedPage.Items)
	if len(truncatedIDs) != 2 {
		t.Fatalf("truncated page ids = %v, want 2 items", truncatedIDs)
	}
	if !truncatedPage.Pagination.HasMore {
		t.Fatalf("truncated page pagination = %+v, want has_more=true", truncatedPage.Pagination)
	}
	if truncatedPage.Pagination.Count != 2 || truncatedPage.Pagination.Limit != 2 || truncatedPage.Pagination.Offset != 0 {
		t.Fatalf("truncated page pagination = %+v, want limit=2 offset=0 count=2", truncatedPage.Pagination)
	}
	// The truncated page is a strict prefix of the complete page: the caller can
	// actually reach the rest by paging.
	for i, id := range truncatedIDs {
		if completeIDs[i] != id {
			t.Fatalf("truncated page ids %v are not a prefix of complete ids %v", truncatedIDs, completeIDs)
		}
	}
	if len(truncatedIDs) == len(completeIDs) {
		t.Fatalf("truncated page %v must differ from complete page %v", truncatedIDs, completeIDs)
	}

	clamped, err := p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
		"action": "search", "all_projects": true, "query": "probepage", "limit": mcp.MaxLimit * 5,
	}))
	if err != nil {
		t.Fatalf("decisions search (oversized): %v", err)
	}
	var clampedPage probePaginatedItems
	if err := json.Unmarshal(clamped, &clampedPage); err != nil {
		t.Fatalf("unmarshal clamped page: %v (raw: %s)", err, clamped)
	}
	if clampedPage.Pagination.Limit != mcp.MaxLimit {
		t.Fatalf("oversized pagination.limit = %d, want clamped to %d", clampedPage.Pagination.Limit, mcp.MaxLimit)
	}
	if probeItemIDs(t, clampedPage.Items)[0] != completeIDs[0] {
		t.Fatalf("oversized page must still return the ranked head %v", completeIDs)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(complete, &raw); err != nil {
		t.Fatalf("unmarshal raw response: %v", err)
	}
	// {"data":[...]} is the pre-pagination shape: it must be gone.
	assertJSONKeys(t, raw, "applied_filters", "items", "pagination")
	var rawPagination map[string]json.RawMessage
	if err := json.Unmarshal(raw["pagination"], &rawPagination); err != nil {
		t.Fatalf("unmarshal raw pagination: %v", err)
	}
	assertJSONKeys(t, rawPagination, "limit", "offset", "count", "has_more")
}

func TestKnowledgeSearchPaginationEnvelope(t *testing.T) {
	ctx := context.Background()
	p, st := newKnowledgePagingPlugin(t)
	seedProbeDecisions(t, st, 3)

	complete, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "search", "all_projects": true, "query": "probepage",
	}))
	if err != nil {
		t.Fatalf("knowledge search (complete): %v", err)
	}
	var completeRaw map[string]json.RawMessage
	if err := json.Unmarshal(complete, &completeRaw); err != nil {
		t.Fatalf("unmarshal complete: %v (raw: %s)", err, complete)
	}
	// The neutral core/knowledge.SearchResult fields are consumed by
	// internal/pluginruntime and core/knowledge/contracttest: they must survive.
	assertJSONKeys(t, completeRaw, "applied_filters", "items", "total_count", "corpus_size", "query", "message", "pagination")
	var completePage probePaginatedItems
	if err := json.Unmarshal(complete, &completePage); err != nil {
		t.Fatalf("unmarshal complete page: %v", err)
	}
	if len(completePage.Items) != 3 || completePage.Pagination.HasMore {
		t.Fatalf("complete page = %d items, pagination %+v; want 3 items, has_more=false", len(completePage.Items), completePage.Pagination)
	}
	if completePage.Pagination.Limit != mcp.DefaultLimit {
		t.Fatalf("default pagination.limit = %d, want %d", completePage.Pagination.Limit, mcp.DefaultLimit)
	}

	truncated, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "search", "all_projects": true, "query": "probepage", "limit": 2,
	}))
	if err != nil {
		t.Fatalf("knowledge search (truncated): %v", err)
	}
	var truncatedPage struct {
		Items      []json.RawMessage `json:"items"`
		TotalCount int               `json:"total_count"`
		Pagination probePagination   `json:"pagination"`
	}
	if err := json.Unmarshal(truncated, &truncatedPage); err != nil {
		t.Fatalf("unmarshal truncated page: %v (raw: %s)", err, truncated)
	}
	if len(truncatedPage.Items) != 2 || !truncatedPage.Pagination.HasMore {
		t.Fatalf("truncated page = %d items, pagination %+v; want 2 items, has_more=true", len(truncatedPage.Items), truncatedPage.Pagination)
	}
	// total_count stays the total match count, not the page size, so the
	// "there is more" signal is visible twice over.
	if truncatedPage.TotalCount != 3 {
		t.Fatalf("truncated total_count = %d, want 3 (the full match count)", truncatedPage.TotalCount)
	}
	if truncatedPage.Pagination.Count != 2 || truncatedPage.Pagination.Limit != 2 {
		t.Fatalf("truncated pagination = %+v, want limit=2 count=2", truncatedPage.Pagination)
	}

	clamped, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "search", "all_projects": true, "query": "probepage", "limit": mcp.MaxLimit * 5,
	}))
	if err != nil {
		t.Fatalf("knowledge search (oversized): %v", err)
	}
	var clampedPage probePaginatedItems
	if err := json.Unmarshal(clamped, &clampedPage); err != nil {
		t.Fatalf("unmarshal clamped page: %v (raw: %s)", err, clamped)
	}
	if clampedPage.Pagination.Limit != mcp.MaxLimit {
		t.Fatalf("oversized pagination.limit = %d, want clamped to %d", clampedPage.Pagination.Limit, mcp.MaxLimit)
	}
	if len(clampedPage.Items) != 3 {
		t.Fatalf("oversized page returned %d items, want all 3 (below the cap)", len(clampedPage.Items))
	}
}

func TestKnowledgeHistoryPaginationEnvelope(t *testing.T) {
	ctx := context.Background()
	p, st := newKnowledgePagingPlugin(t)
	seedProbeHistory(t, st, "dec-probe-history", 3)

	complete, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "history", "decision_id": "dec-probe-history",
	}))
	if err != nil {
		t.Fatalf("knowledge history (complete): %v", err)
	}
	var completePage probePaginatedItems
	if err := json.Unmarshal(complete, &completePage); err != nil {
		t.Fatalf("unmarshal complete page: %v (raw: %s)", err, complete)
	}
	completeIDs := probeItemIDs(t, completePage.Items)
	if len(completeIDs) != 3 {
		t.Fatalf("complete page ids = %v, want all 3 seeded rows", completeIDs)
	}
	if completePage.Pagination.HasMore || completePage.Pagination.Limit != mcp.DefaultLimit {
		t.Fatalf("complete page pagination = %+v, want has_more=false limit=%d", completePage.Pagination, mcp.DefaultLimit)
	}

	truncated, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "history", "decision_id": "dec-probe-history", "limit": 2,
	}))
	if err != nil {
		t.Fatalf("knowledge history (truncated): %v", err)
	}
	var truncatedPage probePaginatedItems
	if err := json.Unmarshal(truncated, &truncatedPage); err != nil {
		t.Fatalf("unmarshal truncated page: %v (raw: %s)", err, truncated)
	}
	truncatedIDs := probeItemIDs(t, truncatedPage.Items)
	if len(truncatedIDs) != 2 || !truncatedPage.Pagination.HasMore {
		t.Fatalf("truncated page = %v, pagination %+v; want 2 items, has_more=true", truncatedIDs, truncatedPage.Pagination)
	}
	for i, id := range truncatedIDs {
		if completeIDs[i] != id {
			t.Fatalf("truncated page ids %v are not a prefix of complete ids %v", truncatedIDs, completeIDs)
		}
	}

	clamped, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
		"action": "history", "decision_id": "dec-probe-history", "limit": mcp.MaxLimit * 5,
	}))
	if err != nil {
		t.Fatalf("knowledge history (oversized): %v", err)
	}
	var clampedPage probePaginatedItems
	if err := json.Unmarshal(clamped, &clampedPage); err != nil {
		t.Fatalf("unmarshal clamped page: %v (raw: %s)", err, clamped)
	}
	if clampedPage.Pagination.Limit != mcp.MaxLimit {
		t.Fatalf("oversized pagination.limit = %d, want clamped to %d", clampedPage.Pagination.Limit, mcp.MaxLimit)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(complete, &raw); err != nil {
		t.Fatalf("unmarshal raw response: %v", err)
	}
	assertJSONKeys(t, raw, "items", "pagination")
}

// TestKnowledgeHistoryOffsetPages proves offset reaches the store for the two
// surfaces that had no offset plumbing: the second page must be disjoint from
// the first and, at the end of the result set, report has_more=false.
func TestKnowledgeHistoryOffsetPages(t *testing.T) {
	ctx := context.Background()
	p, st := newKnowledgePagingPlugin(t)
	seedProbeHistory(t, st, "dec-offset-history", 4)

	page := func(offset int) ([]string, probePagination) {
		t.Helper()
		raw, err := p.HandleRequest(ctx, "knowledge", mustMarshal(t, map[string]any{
			"action": "history", "decision_id": "dec-offset-history", "limit": 2, "offset": offset,
		}))
		if err != nil {
			t.Fatalf("knowledge history offset %d: %v", offset, err)
		}
		var got probePaginatedItems
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal offset %d: %v (raw: %s)", offset, err, raw)
		}
		return probeItemIDs(t, got.Items), got.Pagination
	}

	first, firstPg := page(0)
	second, secondPg := page(2)
	if len(first) != 2 || !firstPg.HasMore || firstPg.Offset != 0 {
		t.Fatalf("first page = %v, pagination %+v; want 2 items with has_more=true", first, firstPg)
	}
	if len(second) != 2 || secondPg.HasMore || secondPg.Offset != 2 {
		t.Fatalf("second page = %v, pagination %+v; want 2 items with has_more=false and offset=2", second, secondPg)
	}
	for _, id := range second {
		for _, prev := range first {
			if id == prev {
				t.Fatalf("offset=2 repeated %q from the first page %v", id, first)
			}
		}
	}
}

// TestDecisionsSearchOffsetPages proves offset reaches the store for decisions
// search as well: the second page must be disjoint from the first. A handler
// that clamped without forwarding the offset would repeat page one.
func TestDecisionsSearchOffsetPages(t *testing.T) {
	ctx := context.Background()
	p, st := newKnowledgePagingPlugin(t)
	seedProbeDecisions(t, st, 4)

	page := func(offset int) ([]string, probePagination) {
		t.Helper()
		raw, err := p.HandleRequest(ctx, "decisions", mustMarshal(t, map[string]any{
			"action": "search", "all_projects": true, "query": "probepage", "limit": 2, "offset": offset,
		}))
		if err != nil {
			t.Fatalf("decisions search offset %d: %v", offset, err)
		}
		var got probePaginatedItems
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal offset %d: %v (raw: %s)", offset, err, raw)
		}
		return probeItemIDs(t, got.Items), got.Pagination
	}

	first, firstPg := page(0)
	second, secondPg := page(2)
	if len(first) != 2 || !firstPg.HasMore || firstPg.Offset != 0 {
		t.Fatalf("first page = %v, pagination %+v; want 2 items with has_more=true", first, firstPg)
	}
	if len(second) != 2 || secondPg.HasMore || secondPg.Offset != 2 {
		t.Fatalf("second page = %v, pagination %+v; want 2 items with has_more=false and offset=2", second, secondPg)
	}
	for _, id := range second {
		for _, prev := range first {
			if id == prev {
				t.Fatalf("offset=2 repeated %q from the first page %v", id, first)
			}
		}
	}
	// The complete set is the concatenation: every seeded row is reachable.
	seen := map[string]bool{}
	for _, id := range first {
		seen[id] = true
	}
	for _, id := range second {
		seen[id] = true
	}
	if len(seen) != 4 {
		t.Fatalf("paging saw %d distinct decisions, want all 4: %v + %v", len(seen), first, second)
	}
}

// TestPaginationProbeRowDetectsMore pins the limit+1 fetch: with exactly
// `limit` rows present there is nothing more, and one extra row flips
// has_more. A handler that fetched only `limit` rows would report
// has_more=false in both cases.
func TestPaginationProbeRowDetectsMore(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		rowCount int
		wantMore bool
	}{
		{name: "exactly the page size", rowCount: 2, wantMore: false},
		{name: "one probe row", rowCount: 3, wantMore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, st := newKnowledgePagingPlugin(t)
			seedProbeDecisions(t, st, tc.rowCount)

			for _, action := range []struct {
				tool   string
				params map[string]any
			}{
				{tool: "decisions", params: map[string]any{"action": "search", "all_projects": true, "query": "probepage", "limit": 2}},
				{tool: "knowledge", params: map[string]any{"action": "search", "all_projects": true, "query": "probepage", "limit": 2}},
			} {
				raw, err := p.HandleRequest(ctx, action.tool, mustMarshal(t, action.params))
				if err != nil {
					t.Fatalf("%s search: %v", action.tool, err)
				}
				var page probePaginatedItems
				if err := json.Unmarshal(raw, &page); err != nil {
					t.Fatalf("%s search unmarshal: %v (raw: %s)", action.tool, err, raw)
				}
				if page.Pagination.HasMore != tc.wantMore {
					t.Fatalf("%s search has_more = %v with %d rows and limit 2, want %v",
						action.tool, page.Pagination.HasMore, tc.rowCount, tc.wantMore)
				}
			}
		})
	}
}
