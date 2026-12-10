package integration_test

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/entity"
	internalmcp "wefthq.dev/weft/internal/mcp"
	internalplugin "wefthq.dev/weft/internal/plugin"

	gomcp "github.com/mark3labs/mcp-go/mcp"
)

const (
	fixtureOwner = "neutral-fixture"
	fixtureTool  = "records"
	fixtureKind  = entity.Kind("item")
)

//go:embed v8_3_neutral_contract_test.go testdata/v8.3/baseline-routing-bench.txt
var fixtureSources embed.FS

type neutralFixture struct {
	manifest  internalplugin.Manifest
	provider  *itemProvider
	handler   *internalplugin.ToolsHandler
	transport *internalplugin.EmbeddedTransport
	proxy     *internalmcp.PluginProxyTool
}

type contextPacket struct {
	Source        string         `json:"source"`
	Evidence      []string       `json:"evidence"`
	Relation      string         `json:"relation"`
	ContextWindow string         `json:"context_window"`
	Data          map[string]any `json:"data,omitempty"`
}

type routeArgs struct {
	Action         string `json:"action"`
	Name           string `json:"name,omitempty"`
	RefID          string `json:"ref_id,omitempty"`
	Marker         string `json:"marker,omitempty"`
	Query          string `json:"query,omitempty"`
	IfMatchVersion string `json:"if_match_version,omitempty"`
}

type routeResult struct {
	Action        string          `json:"action"`
	Count         int             `json:"count,omitempty"`
	Record        *entity.Record  `json:"record,omitempty"`
	Records       []entity.Record `json:"records,omitempty"`
	ContextPacket *contextPacket  `json:"context_packet,omitempty"`
}

func newNeutralFixture(tb testing.TB) *neutralFixture {
	tb.Helper()

	provider := newItemProvider()
	handler := internalplugin.NewToolsHandler()
	transport := internalplugin.NewEmbeddedTransport()
	fixture := &neutralFixture{
		manifest: internalplugin.Manifest{
			Name:        fixtureOwner,
			Version:     "v8.3.0-test",
			Description: "Neutral contract fixture",
			Bundle: &internalplugin.Bundle{
				Tools: []internalplugin.BundleTool{{
					Name:        fixtureTool,
					Description: "Neutral record operations",
					Schema:      recordsSchema(),
					Component:   "tools",
				}},
				Entities: []internalplugin.BundleEntity{{
					Name: string(fixtureKind),
					Schema: map[string]interface{}{
						"type": "object",
						"properties": map[string]interface{}{
							"name": map[string]interface{}{"type": "string"},
						},
					},
				}},
			},
		},
		provider:  provider,
		handler:   handler,
		transport: transport,
	}

	if err := handler.RegisterOwned(fixtureOwner, fixtureTool, fixture.handleRecords); err != nil {
		tb.Fatalf("RegisterOwned: %v", err)
	}
	if err := transport.RegisterHandler("tools", "handle", handler.HandlerFunc()); err != nil {
		tb.Fatalf("RegisterHandler: %v", err)
	}
	fixture.proxy = internalmcp.NewPluginProxyTool(
		fixtureTool,
		"Neutral record operations",
		recordsSchema(),
		transport,
		"tools",
		time.Second,
	)
	return fixture
}

func recordsSchema() map[string]any {
	return map[string]any{
		"type":        "object",
		"description": "Neutral record operations",
		"required":    []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"description": "Operation",
				"enum":        []any{"create", "list", "touch", "context_lookup", "inspect"},
			},
		},
		"oneOf": []any{
			map[string]any{
				"required": []any{"action", "name"},
				"properties": map[string]any{
					"action": map[string]any{"const": "create"},
					"name":   map[string]any{"type": "string"},
				},
			},
			map[string]any{
				"required": []any{"action"},
				"properties": map[string]any{
					"action": map[string]any{"const": "list"},
					"limit":  map[string]any{"type": "integer"},
				},
			},
			map[string]any{
				"required": []any{"action", "ref_id"},
				"properties": map[string]any{
					"action":           map[string]any{"const": "touch"},
					"ref_id":           map[string]any{"type": "string"},
					"marker":           map[string]any{"type": "string"},
					"if_match_version": map[string]any{"type": "string"},
				},
			},
			map[string]any{
				"required": []any{"action", "query"},
				"properties": map[string]any{
					"action": map[string]any{"const": "context_lookup"},
					"query":  map[string]any{"type": "string"},
				},
			},
			map[string]any{
				"required": []any{"action", "query"},
				"properties": map[string]any{
					"action": map[string]any{"const": "inspect"},
					"query":  map[string]any{"type": "string"},
				},
			},
		},
	}
}

func (f *neutralFixture) handleRecords(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var args routeArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil, &internalplugin.ProtocolError{Code: "INVALID_PARAMS", Message: err.Error()}
	}

	switch args.Action {
	case "create":
		if args.Name == "" {
			return nil, &internalplugin.ProtocolError{Code: "INVALID_PARAMS", Message: "name is required"}
		}
		record, err := f.provider.Create(ctx, entity.CreateOp{
			Kind: fixtureKind,
			Data: map[string]any{"name": args.Name},
		})
		if err != nil {
			return nil, protocolErrorForEntity(err)
		}
		return json.Marshal(routeResult{Action: args.Action, Record: &record})
	case "list":
		records, err := f.provider.List(ctx, entity.ListOp{Kind: fixtureKind})
		if err != nil {
			return nil, protocolErrorForEntity(err)
		}
		return json.Marshal(routeResult{Action: args.Action, Count: len(records), Records: records})
	case "touch":
		result, err := f.provider.Action(ctx, entity.ActionOp{
			Ref:            entity.Ref{Kind: fixtureKind, ID: args.RefID},
			Action:         args.Action,
			Data:           map[string]any{"marker": args.Marker},
			IfMatchVersion: args.IfMatchVersion,
		})
		if err != nil {
			return nil, protocolErrorForEntity(err)
		}
		return json.Marshal(routeResult{Action: args.Action, Record: result.Record})
	case "context_lookup", "inspect":
		packet := f.lookupContext(args.Query)
		return json.Marshal(routeResult{Action: args.Action, ContextPacket: &packet})
	default:
		return nil, &internalplugin.ProtocolError{Code: "INVALID_PARAMS", Message: fmt.Sprintf("unknown action %q", args.Action)}
	}
}

func (f *neutralFixture) lookupContext(query string) contextPacket {
	if query == "" {
		query = "empty"
	}
	return contextPacket{
		Source:        fixtureOwner,
		Evidence:      []string{"in-memory fixture"},
		Relation:      "about",
		ContextWindow: "v8.3-neutral-contract",
		Data:          map[string]any{"query": query, "kind": string(fixtureKind)},
	}
}

func protocolErrorForEntity(err error) error {
	code, ok := entity.ErrorCodeFor(err)
	if !ok {
		return &internalplugin.ProtocolError{Code: "TOOL_ERROR", Message: err.Error()}
	}
	return &internalplugin.ProtocolError{Code: strings.ToUpper(string(code)), Message: err.Error()}
}

type itemProvider struct {
	mu      sync.Mutex
	nextID  int
	now     func() time.Time
	records map[string]entity.Record
	history map[string][]entity.Transition
}

func newItemProvider() *itemProvider {
	return &itemProvider{
		now:     time.Now,
		records: make(map[string]entity.Record),
		history: make(map[string][]entity.Transition),
	}
}

var (
	_ entity.Provider       = (*itemProvider)(nil)
	_ entity.ActionProvider = (*itemProvider)(nil)
)

func (p *itemProvider) Kinds() []entity.Kind {
	return []entity.Kind{fixtureKind}
}

func (p *itemProvider) Capabilities(kind entity.Kind) entity.Capabilities {
	if kind != fixtureKind {
		return entity.Capabilities{}
	}
	return entity.Capabilities{
		Create:      true,
		Get:         true,
		List:        true,
		Update:      true,
		Delete:      true,
		BatchUpdate: true,
		Action:      true,
		Lifecycle:   true,
		History:     true,
	}
}

func (p *itemProvider) Create(_ context.Context, op entity.CreateOp) (entity.Record, error) {
	if op.Kind != fixtureKind {
		return entity.Record{}, fmt.Errorf("%w: kind %q", entity.ErrInvalid, op.Kind)
	}
	name, _ := op.Data["name"].(string)
	if name == "" {
		return entity.Record{}, fmt.Errorf("%w: name is required", entity.ErrInvalid)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.nextID++
	now := p.now().UTC()
	record := entity.Record{
		Ref:       entity.Ref{Kind: fixtureKind, ID: fmt.Sprintf("item-%03d", p.nextID)},
		Data:      copyData(op.Data),
		Lifecycle: entity.LifecycleStage("fresh"),
		Version:   "v1",
		CreatedAt: now,
		UpdatedAt: now,
	}
	p.records[record.Ref.ID] = record
	p.history[record.Ref.ID] = append(p.history[record.Ref.ID], entity.Transition{
		Ref:     record.Ref,
		ToStage: record.Lifecycle,
		ActorID: "fixture",
		Reason:  "created",
		At:      now,
	})
	return copyRecord(record), nil
}

func (p *itemProvider) Get(_ context.Context, op entity.GetOp) (entity.Record, error) {
	if err := validateRef(op.Ref); err != nil {
		return entity.Record{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	record, ok := p.records[op.Ref.ID]
	if !ok {
		return entity.Record{}, fmt.Errorf("%w: %s", entity.ErrNotFound, op.Ref.ID)
	}
	return copyRecord(record), nil
}

func (p *itemProvider) List(_ context.Context, op entity.ListOp) ([]entity.Record, error) {
	if op.Kind != fixtureKind {
		return nil, fmt.Errorf("%w: kind %q", entity.ErrInvalid, op.Kind)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	ids := make([]string, 0, len(p.records))
	for id := range p.records {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	out := make([]entity.Record, 0, len(ids))
	for _, id := range ids {
		record := p.records[id]
		if matchesFilter(record, op.Filter) {
			out = append(out, copyRecord(record))
		}
	}
	if op.Page.Limit > 0 && op.Page.Limit < len(out) {
		out = out[:op.Page.Limit]
	}
	return out, nil
}

func (p *itemProvider) Update(_ context.Context, op entity.UpdateOp) (entity.Record, error) {
	if err := validateRef(op.Ref); err != nil {
		return entity.Record{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	record, ok := p.records[op.Ref.ID]
	if !ok {
		return entity.Record{}, fmt.Errorf("%w: %s", entity.ErrNotFound, op.Ref.ID)
	}
	if err := checkVersion(record.Version, op.IfMatchVersion); err != nil {
		return entity.Record{}, err
	}
	record.Data = mergeData(record.Data, op.Data)
	record.Version = bumpVersion(record.Version)
	record.UpdatedAt = p.now().UTC()
	p.records[op.Ref.ID] = record
	return copyRecord(record), nil
}

func (p *itemProvider) Delete(_ context.Context, op entity.DeleteOp) error {
	if err := validateRef(op.Ref); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.records[op.Ref.ID]; !ok {
		return fmt.Errorf("%w: %s", entity.ErrNotFound, op.Ref.ID)
	}
	delete(p.records, op.Ref.ID)
	return nil
}

func (p *itemProvider) BatchUpdate(ctx context.Context, op entity.BatchUpdateOp) (int, error) {
	if op.Filter.IsEmpty() {
		return 0, fmt.Errorf("%w: filter is required", entity.ErrInvalid)
	}
	records, err := p.List(ctx, entity.ListOp{Kind: op.Kind, Filter: op.Filter})
	if err != nil {
		return 0, err
	}
	for _, record := range records {
		if _, err := p.Update(ctx, entity.UpdateOp{Ref: record.Ref, Data: op.Data, IfMatchVersion: record.Version}); err != nil {
			return 0, err
		}
	}
	return len(records), nil
}

func (p *itemProvider) Transition(_ context.Context, op entity.LifecycleOp) (entity.Record, error) {
	if err := validateRef(op.Ref); err != nil {
		return entity.Record{}, err
	}
	if op.Stage == "" {
		return entity.Record{}, fmt.Errorf("%w: stage is required", entity.ErrInvalid)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	record, ok := p.records[op.Ref.ID]
	if !ok {
		return entity.Record{}, fmt.Errorf("%w: %s", entity.ErrNotFound, op.Ref.ID)
	}
	if record.Lifecycle == op.Stage {
		return entity.Record{}, fmt.Errorf("%w: stage already set", entity.ErrInvalid)
	}
	if err := checkVersion(record.Version, op.IfMatchVersion); err != nil {
		return entity.Record{}, err
	}
	now := p.now().UTC()
	from := record.Lifecycle
	record.Lifecycle = op.Stage
	record.Version = bumpVersion(record.Version)
	record.UpdatedAt = now
	p.records[op.Ref.ID] = record
	p.history[op.Ref.ID] = append(p.history[op.Ref.ID], entity.Transition{
		Ref:       record.Ref,
		FromStage: from,
		ToStage:   op.Stage,
		ActorID:   op.ActorID,
		Reason:    op.Reason,
		At:        now,
	})
	return copyRecord(record), nil
}

func (p *itemProvider) History(_ context.Context, ref entity.Ref) ([]entity.Transition, error) {
	if err := validateRef(ref); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.records[ref.ID]; !ok {
		return nil, fmt.Errorf("%w: %s", entity.ErrNotFound, ref.ID)
	}
	out := append([]entity.Transition(nil), p.history[ref.ID]...)
	return out, nil
}

func (p *itemProvider) Action(_ context.Context, op entity.ActionOp) (entity.ActionResult, error) {
	if err := validateRef(op.Ref); err != nil {
		return entity.ActionResult{}, err
	}
	if op.Action != "touch" {
		return entity.ActionResult{}, fmt.Errorf("%w: action %q", entity.ErrInvalid, op.Action)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	record, ok := p.records[op.Ref.ID]
	if !ok {
		return entity.ActionResult{}, fmt.Errorf("%w: %s", entity.ErrNotFound, op.Ref.ID)
	}
	if err := checkVersion(record.Version, op.IfMatchVersion); err != nil {
		return entity.ActionResult{}, err
	}
	record.Data = mergeData(record.Data, map[string]any{
		"marker":  op.Data["marker"],
		"touched": true,
	})
	record.Version = bumpVersion(record.Version)
	record.UpdatedAt = p.now().UTC()
	p.records[op.Ref.ID] = record
	copied := copyRecord(record)
	return entity.ActionResult{Ref: copied.Ref, Record: &copied, Version: copied.Version}, nil
}

func validateRef(ref entity.Ref) error {
	if ref.Kind != fixtureKind || ref.ID == "" {
		return fmt.Errorf("%w: ref is required", entity.ErrInvalid)
	}
	return nil
}

func checkVersion(current, want string) error {
	if want != "" && current != want {
		return fmt.Errorf("%w: version mismatch", entity.ErrConflict)
	}
	return nil
}

func bumpVersion(version string) string {
	n, err := strconv.Atoi(strings.TrimPrefix(version, "v"))
	if err != nil {
		n = 0
	}
	return fmt.Sprintf("v%d", n+1)
}

func copyRecord(record entity.Record) entity.Record {
	record.Data = copyData(record.Data)
	return record
}

func copyData(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func mergeData(base, patch map[string]any) map[string]any {
	out := copyData(base)
	for k, v := range patch {
		out[k] = v
	}
	return out
}

func matchesFilter(record entity.Record, filter entity.Filter) bool {
	for _, predicate := range filter.Predicates {
		if predicate.Op != entity.OpEqual {
			return false
		}
		if record.Data[predicate.Field] != predicate.Value {
			return false
		}
	}
	return true
}

func TestV83NeutralFixtureContractsInteroperate(t *testing.T) {
	fixture := newNeutralFixture(t)
	if fixture.manifest.Name != fixtureOwner {
		t.Fatalf("fixture owner = %q, want %q", fixture.manifest.Name, fixtureOwner)
	}
	if len(fixture.manifest.Bundle.Entities) != 1 || fixture.manifest.Bundle.Entities[0].Name != string(fixtureKind) {
		t.Fatalf("manifest entities = %+v", fixture.manifest.Bundle.Entities)
	}
	if len(fixture.manifest.Bundle.Tools) != 1 || fixture.manifest.Bundle.Tools[0].Name != fixtureTool {
		t.Fatalf("manifest tools = %+v", fixture.manifest.Bundle.Tools)
	}

	created, err := fixture.provider.Create(context.Background(), entity.CreateOp{
		Kind: fixtureKind,
		Data: map[string]any{"name": "alpha"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	listed, err := fixture.provider.List(context.Background(), entity.ListOp{Kind: fixtureKind})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 1 || listed[0].Ref != created.Ref {
		t.Fatalf("List returned %+v, want only %+v", listed, created.Ref)
	}

	actionResult, err := fixture.provider.Action(context.Background(), entity.ActionOp{
		Ref:            created.Ref,
		Action:         "touch",
		Data:           map[string]any{"marker": "direct"},
		IfMatchVersion: created.Version,
	})
	if err != nil {
		t.Fatalf("Action: %v", err)
	}
	if actionResult.Record == nil || actionResult.Record.Data["marker"] != "direct" {
		t.Fatalf("Action record = %+v", actionResult.Record)
	}
	if actionResult.Version == created.Version {
		t.Fatalf("Action version = %q, want a new OCC token", actionResult.Version)
	}

	routeList := callHandler(t, fixture.handler, map[string]any{"action": "list"})
	if routeList.Count != 1 || routeList.Records[0].Ref != created.Ref {
		t.Fatalf("route list = %+v", routeList)
	}

	definition := fixture.proxy.Definition()
	var schema map[string]any
	if err := json.Unmarshal(definition.RawInputSchema, &schema); err != nil {
		t.Fatalf("proxy schema: %v", err)
	}
	if _, ok := schema["oneOf"]; ok {
		t.Fatalf("proxy schema still has top-level oneOf: %s", definition.RawInputSchema)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("proxy schema properties = %T", schema["properties"])
	}
	for _, name := range []string{"action", "name", "ref_id", "marker", "query"} {
		if _, ok := props[name]; !ok {
			t.Fatalf("proxy schema missing property %q: %v", name, props)
		}
	}

	proxyResult := callProxy(t, fixture.proxy, map[string]any{
		"action": "inspect",
		"query":  "alpha",
	})
	if proxyResult.ContextPacket == nil {
		t.Fatalf("proxy context result = %+v", proxyResult)
	}
	if proxyResult.ContextPacket.Source != fixtureOwner {
		t.Fatalf("context source = %q, want %q", proxyResult.ContextPacket.Source, fixtureOwner)
	}
	if proxyResult.ContextPacket.ContextWindow != "v8.3-neutral-contract" {
		t.Fatalf("context window = %q", proxyResult.ContextPacket.ContextWindow)
	}

	if _, err := fixture.provider.Action(context.Background(), entity.ActionOp{
		Ref:            created.Ref,
		Action:         "touch",
		IfMatchVersion: created.Version,
	}); !errors.Is(err, entity.ErrConflict) {
		t.Fatalf("stale action error = %v, want ErrConflict", err)
	}
}

func TestV83NeutralFixtureNoForbiddenNames(t *testing.T) {
	pattern := regexp.MustCompile(`\b(` + strings.Join([]string{
		"Ta" + "sk",
		"Re" + "lease",
		"Pro" + "ject",
		"De" + "sign",
		"Ep" + "ic",
		"Jour" + "ney",
	}, "|") + `)\b`)

	if err := fs.WalkDir(fixtureSources, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || (!strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, ".txt")) {
			return nil
		}
		content, err := fixtureSources.ReadFile(path)
		if err != nil {
			return err
		}
		if match := pattern.Find(content); match != nil {
			t.Fatalf("%s contains forbidden name %q", path, match)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkV83FixtureRouting(b *testing.B) {
	fixture := newNeutralFixture(b)
	seedFixtureRecord(b, fixture)
	req := proxyRequest(map[string]any{"action": "context_lookup", "query": "bench"})
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := fixture.proxy.Handle(ctx, req)
		if err != nil {
			b.Fatalf("proxy Handle: %v", err)
		}
		if result.IsError {
			b.Fatalf("proxy Handle returned error result: %+v", result.Content)
		}
	}
}

func seedFixtureRecord(tb testing.TB, fixture *neutralFixture) entity.Record {
	tb.Helper()
	record, err := fixture.provider.Create(context.Background(), entity.CreateOp{
		Kind: fixtureKind,
		Data: map[string]any{"name": "seed"},
	})
	if err != nil {
		tb.Fatalf("seed Create: %v", err)
	}
	return record
}

func callHandler(tb testing.TB, handler *internalplugin.ToolsHandler, args map[string]any) routeResult {
	tb.Helper()
	argsRaw, err := json.Marshal(args)
	if err != nil {
		tb.Fatalf("marshal args: %v", err)
	}
	params, err := json.Marshal(map[string]any{
		"tool":      fixtureTool,
		"arguments": json.RawMessage(argsRaw),
	})
	if err != nil {
		tb.Fatalf("marshal params: %v", err)
	}
	raw, err := handler.HandlerFunc()(context.Background(), params)
	if err != nil {
		tb.Fatalf("handler: %v", err)
	}
	return decodeRouteResult(tb, raw)
}

func callProxy(tb testing.TB, proxy *internalmcp.PluginProxyTool, args map[string]any) routeResult {
	tb.Helper()
	result, err := proxy.Handle(context.Background(), proxyRequest(args))
	if err != nil {
		tb.Fatalf("proxy Handle: %v", err)
	}
	if result.IsError {
		tb.Fatalf("proxy error result: %+v", result.Content)
	}
	if len(result.Content) != 1 {
		tb.Fatalf("proxy content length = %d", len(result.Content))
	}
	text, ok := result.Content[0].(gomcp.TextContent)
	if !ok {
		tb.Fatalf("proxy content = %T, want text", result.Content[0])
	}
	return decodeRouteResult(tb, []byte(text.Text))
}

func proxyRequest(args map[string]any) gomcp.CallToolRequest {
	req := gomcp.CallToolRequest{}
	req.Params.Name = fixtureTool
	req.Params.Arguments = args
	return req
}

func decodeRouteResult(tb testing.TB, raw []byte) routeResult {
	tb.Helper()
	var result routeResult
	if err := json.Unmarshal(raw, &result); err != nil {
		tb.Fatalf("unmarshal result %s: %v", raw, err)
	}
	return result
}
