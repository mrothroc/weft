// Package listpaging checks byte-bounded pages at providers' public read boundary.
package listpaging

import (
	"encoding/json"
	"fmt"
)

// Surface names a public tool action. Providers map the name to their routes.
type Surface struct{ Tool, Action string }

type Mode string

const (
	Walk      Mode = "walk"
	SingleRow Mode = "single_row"
	Metadata  Mode = "metadata"
)

// Case supplies the budget and request limit that the provider must configure
// for a fixture. Walk fixtures must force an early byte cutoff.
type Case struct {
	Surface Surface
	Mode    Mode
	Budget  int
	Limit   int
}

func Cases() []Case {
	surfaces := []Surface{
		{"tasks", "list"}, {"releases", "list"}, {"epics", "list"}, {"journeys", "list"},
		{"designs", "list"}, {"projects", "list"}, {"decisions", "list"}, {"decisions", "search"},
		{"knowledge", "search"}, {"knowledge", "history"}, {"tasks", "list_queue"},
		{"tasks", "list_status_history"}, {"tasks", "list_gate_evaluations"}, {"tasks", "list_work_logs"},
	}
	cases := make([]Case, 0, len(surfaces)+2)
	for _, surface := range surfaces {
		cases = append(cases, Case{Surface: surface, Mode: Walk, Budget: 4096, Limit: 8})
	}
	for _, mode := range []Mode{SingleRow, Metadata} {
		cases = append(cases, Case{Surface: Surface{"tasks", "list"}, Mode: mode, Budget: 1024, Limit: 8})
	}
	return cases
}

// Shape describes existing wire keys. An empty RowsKey denotes a bare array.
// A nonempty CountKey expects a continuation flag beside that count, in
// PaginationKey if supplied or in the top-level object otherwise.
type Shape struct {
	RowsKey       string
	IDKey         string
	PaginationKey string
	CountKey      string
}

type Row struct {
	ID     string
	Fields map[string]string
}

type Refusal struct {
	Code   string
	Cause  string
	Offset int
	Budget int
}

type Response struct {
	Raw     []byte
	Refusal *Refusal
}

// Fixture supplies the seeded rows in expected order and calls the actual
// public handler. Raw must be its original response bytes, including metadata.
type Fixture struct {
	Shape Shape
	Rows  []Row
	Read  func(limit, offset int) (Response, error)
}

// ConformanceT keeps the runner independent of the provider's test framework.
type ConformanceT interface {
	Helper()
	Run(string, func(ConformanceT)) bool
	Fatalf(string, ...any)
}

func RunConformance(t ConformanceT, setup func(ConformanceT, Case) Fixture) {
	t.Helper()
	for _, c := range Cases() {
		t.Run(c.Surface.Tool+"."+c.Surface.Action+"/"+string(c.Mode), func(st ConformanceT) {
			if err := Check(c, setup(st, c)); err != nil {
				st.Fatalf("%v", err)
			}
		})
	}
}

// Check walks one fixture and checks the exact response bytes and decoded rows.
func Check(c Case, f Fixture) error {
	if f.Read == nil || c.Budget <= 0 || c.Limit <= 0 {
		return fmt.Errorf("missing read adapter, budget or limit")
	}
	if c.Mode == SingleRow || c.Mode == Metadata {
		response, err := f.Read(c.Limit, 0)
		if err != nil {
			return err
		}
		want := Refusal{Code: "FRAME_TOO_LARGE", Cause: string(c.Mode), Budget: c.Budget}
		if len(response.Raw) != 0 || response.Refusal == nil || *response.Refusal != want {
			return fmt.Errorf("oversized %s: got %d success bytes and refusal %+v, want %+v", c.Mode, len(response.Raw), response.Refusal, want)
		}
		return nil
	}
	if c.Mode != Walk || len(f.Rows) < 2 || f.Shape.IDKey == "" {
		return fmt.Errorf("invalid walk fixture")
	}
	seen := make(map[string]bool, len(f.Rows))
	short := false
	for offset := 0; ; {
		response, err := f.Read(c.Limit, offset)
		if err != nil {
			return err
		}
		if response.Refusal != nil {
			return fmt.Errorf("offset %d: unexpected refusal %+v", offset, response.Refusal)
		}
		if len(response.Raw) > c.Budget {
			return fmt.Errorf("offset %d: page bytes %d exceed budget %d", offset, len(response.Raw), c.Budget)
		}
		rows, page, err := decodePage(response.Raw, f.Shape)
		if err != nil {
			return fmt.Errorf("offset %d: %w", offset, err)
		}
		if len(rows) > c.Limit || len(rows) > len(f.Rows)-offset {
			return fmt.Errorf("offset %d: unexpected count %d", offset, len(rows))
		}
		for i, row := range rows {
			want := f.Rows[offset+i]
			if err := checkRow(row, want, f.Shape.IDKey, seen); err != nil {
				return fmt.Errorf("row %d: %w", offset+i, err)
			}
		}
		next := offset + len(rows)
		more := next < len(f.Rows)
		if f.Shape.CountKey != "" {
			if err := checkContinuation(page, f.Shape, c.Limit, offset, len(rows), more); err != nil {
				return err
			}
		}
		if len(rows) == 0 && more {
			return fmt.Errorf("offset %d: empty page before all rows were returned", offset)
		}
		short = short || (more && len(rows) < c.Limit)
		if !more && (f.Shape.CountKey != "" || len(rows) == 0) {
			break
		}
		offset = next
	}
	if !short {
		return fmt.Errorf("fixture did not observe a short page with more rows")
	}
	return nil
}

func decodePage(raw []byte, shape Shape) ([]map[string]json.RawMessage, map[string]json.RawMessage, error) {
	var rows []map[string]json.RawMessage
	var object, page map[string]json.RawMessage
	if shape.RowsKey != "" {
		if err := json.Unmarshal(raw, &object); err != nil {
			return nil, nil, err
		}
		raw = object[shape.RowsKey]
		page = object
		if shape.PaginationKey != "" {
			if err := json.Unmarshal(object[shape.PaginationKey], &page); err != nil {
				return nil, nil, fmt.Errorf("pagination: %w", err)
			}
		}
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, nil, fmt.Errorf("rows: %w", err)
	}
	if rows == nil {
		return nil, nil, fmt.Errorf("rows must be a JSON array")
	}
	return rows, page, nil
}

func checkRow(row map[string]json.RawMessage, want Row, idKey string, seen map[string]bool) error {
	var id string
	if err := json.Unmarshal(row[idKey], &id); err != nil || id == "" || id != want.ID || seen[id] {
		return fmt.Errorf("row ID %q, want unique ID %q", id, want.ID)
	}
	seen[id] = true
	for key, value := range want.Fields {
		var actual *string
		if err := json.Unmarshal(row[key], &actual); err != nil || actual == nil || *actual != value {
			return fmt.Errorf("row %q field %q changed", id, key)
		}
	}
	return nil
}

func checkContinuation(page map[string]json.RawMessage, shape Shape, limit, offset, count int, more bool) error {
	var actualMore *bool
	if err := json.Unmarshal(page["has_more"], &actualMore); err != nil || actualMore == nil || *actualMore != more {
		return fmt.Errorf("offset %d: has_more must be %t", offset, more)
	}
	for _, field := range []struct {
		key  string
		want int
	}{{shape.CountKey, count}, {"limit", limit}, {"offset", offset}} {
		value := page[field.key]
		if value == nil && shape.PaginationKey == "" && field.key != shape.CountKey {
			continue
		}
		var actual *int
		if err := json.Unmarshal(value, &actual); err != nil || actual == nil || *actual != field.want {
			return fmt.Errorf("offset %d: pagination %s must be %d", offset, field.key, field.want)
		}
	}
	return nil
}
