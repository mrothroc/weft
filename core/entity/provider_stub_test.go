package entity

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"testing"
	"time"
)

type stubProvider struct {
	mu      sync.Mutex
	kinds   []Kind
	caps    map[Kind]Capabilities
	data    map[Ref]map[string]any
	stage   map[Ref]LifecycleStage
	version map[Ref]string
	created map[Ref]time.Time
	updated map[Ref]time.Time
	history map[Ref][]Transition
	nextID  int
}

var (
	_ Provider           = (*stubProvider)(nil)
	_ ActionProvider     = (*stubProvider)(nil)
	_ ValidationProvider = (*stubProvider)(nil)
)

func newStub(t *testing.T, kinds []Kind, caps map[Kind]Capabilities) *stubProvider {
	t.Helper()
	return &stubProvider{
		kinds:   kinds,
		caps:    caps,
		data:    map[Ref]map[string]any{},
		stage:   map[Ref]LifecycleStage{},
		version: map[Ref]string{},
		created: map[Ref]time.Time{},
		updated: map[Ref]time.Time{},
		history: map[Ref][]Transition{},
	}
}

func newFullProvider(t *testing.T) *stubProvider {
	t.Helper()
	full := Capabilities{
		Create: true, Get: true, List: true, Update: true,
		Delete: true, BatchUpdate: true, Action: true,
		Lifecycle: true, History: true, Validate: true,
	}
	return newStub(t, []Kind{"item", "bundle", "note"}, map[Kind]Capabilities{
		"item":   full,
		"bundle": {Create: true, Get: true, List: true, Update: true, Delete: true, Validate: true},
		"note":   {Create: true, Get: true, List: true, Update: true, Delete: true},
	})
}

func (s *stubProvider) Kinds() []Kind { return append([]Kind(nil), s.kinds...) }

func (s *stubProvider) Capabilities(kind Kind) Capabilities {
	if c, ok := s.caps[kind]; ok {
		return c
	}
	return Capabilities{}
}

func (s *stubProvider) hasKind(k Kind) bool {
	for _, x := range s.kinds {
		if x == k {
			return true
		}
	}
	return false
}

func (s *stubProvider) validateRef(ref Ref) error {
	if ref.Kind == "" || ref.ID == "" {
		return fmt.Errorf("ref required: %w", ErrInvalid)
	}
	if !s.hasKind(ref.Kind) {
		return fmt.Errorf("unknown kind %q: %w", ref.Kind, ErrInvalid)
	}
	return nil
}

func (s *stubProvider) Create(_ context.Context, op CreateOp) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasKind(op.Kind) {
		return Record{}, fmt.Errorf("unknown kind %q: %w", op.Kind, ErrInvalid)
	}
	s.nextID++
	ref := Ref{Kind: op.Kind, ID: fmt.Sprintf("id-%d", s.nextID)}
	now := time.Now().UTC()
	d := cloneMap(op.Data)
	s.data[ref] = d
	s.version[ref] = fmt.Sprintf("v%d", s.nextID)
	s.created[ref] = now
	s.updated[ref] = now
	if v, ok := d["status"].(string); ok {
		s.stage[ref] = LifecycleStage(v)
	}
	return s.snapshot(ref), nil
}

func (s *stubProvider) Get(_ context.Context, op GetOp) (Record, error) {
	if err := s.validateRef(op.Ref); err != nil {
		return Record{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[op.Ref]; !ok {
		return Record{}, fmt.Errorf("%w: %v", ErrNotFound, op.Ref)
	}
	return s.snapshot(op.Ref), nil
}

func (s *stubProvider) List(_ context.Context, op ListOp) ([]Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasKind(op.Kind) {
		return nil, fmt.Errorf("unknown kind %q: %w", op.Kind, ErrInvalid)
	}
	out := []Record{}
	for ref, d := range s.data {
		if ref.Kind != op.Kind {
			continue
		}
		ok, err := matchAll(op.Filter, d)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, s.snapshot(ref))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref.ID < out[j].Ref.ID })
	if op.Page.Limit > 0 && len(out) > op.Page.Limit {
		out = out[:op.Page.Limit]
	}
	return out, nil
}

func (s *stubProvider) Update(_ context.Context, op UpdateOp) (Record, error) {
	if err := s.validateRef(op.Ref); err != nil {
		return Record{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data[op.Ref]
	if !ok {
		return Record{}, fmt.Errorf("%w: %v", ErrNotFound, op.Ref)
	}
	if op.IfMatchVersion != "" && op.IfMatchVersion != s.version[op.Ref] {
		return Record{}, fmt.Errorf("OCC mismatch: %w", ErrConflict)
	}
	for k, v := range op.Data {
		d[k] = v
	}
	s.bump(op.Ref)
	return s.snapshot(op.Ref), nil
}

func (s *stubProvider) Delete(_ context.Context, op DeleteOp) error {
	if err := s.validateRef(op.Ref); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[op.Ref]; !ok {
		return fmt.Errorf("%w: %v", ErrNotFound, op.Ref)
	}
	delete(s.data, op.Ref)
	delete(s.version, op.Ref)
	delete(s.stage, op.Ref)
	delete(s.created, op.Ref)
	delete(s.updated, op.Ref)
	delete(s.history, op.Ref)
	return nil
}

func (s *stubProvider) BatchUpdate(_ context.Context, op BatchUpdateOp) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasKind(op.Kind) {
		return 0, fmt.Errorf("unknown kind %q: %w", op.Kind, ErrInvalid)
	}
	if op.Filter.IsEmpty() {
		return 0, fmt.Errorf("batch update requires non-empty filter: %w", ErrInvalid)
	}
	count := 0
	for ref, d := range s.data {
		if ref.Kind != op.Kind {
			continue
		}
		ok, err := matchAll(op.Filter, d)
		if err != nil {
			return 0, err
		}
		if !ok {
			continue
		}
		for k, v := range op.Data {
			d[k] = v
		}
		s.bump(ref)
		count++
	}
	return count, nil
}

func (s *stubProvider) Transition(_ context.Context, op LifecycleOp) (Record, error) {
	if err := s.validateRef(op.Ref); err != nil {
		return Record{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Capabilities(op.Ref.Kind).Lifecycle {
		return Record{}, fmt.Errorf("lifecycle unsupported for kind %q: %w", op.Ref.Kind, ErrProviderUnavailable)
	}
	if op.Stage == "" {
		return Record{}, fmt.Errorf("stage required: %w", ErrInvalid)
	}
	d, ok := s.data[op.Ref]
	if !ok {
		return Record{}, fmt.Errorf("%w: %v", ErrNotFound, op.Ref)
	}
	if op.IfMatchVersion != "" && op.IfMatchVersion != s.version[op.Ref] {
		return Record{}, fmt.Errorf("OCC mismatch: %w", ErrConflict)
	}
	from := s.stage[op.Ref]
	if from == op.Stage {
		return Record{}, fmt.Errorf("already at stage %q: %w", op.Stage, ErrInvalid)
	}
	s.stage[op.Ref] = op.Stage
	d["status"] = string(op.Stage)
	for k, v := range op.Extras {
		d[k] = v
	}
	s.bump(op.Ref)
	s.history[op.Ref] = append(s.history[op.Ref], Transition{
		Ref:       op.Ref,
		FromStage: from,
		ToStage:   op.Stage,
		ActorID:   op.ActorID,
		Reason:    op.Reason,
		At:        s.updated[op.Ref],
	})
	return s.snapshot(op.Ref), nil
}

func (s *stubProvider) History(_ context.Context, ref Ref) ([]Transition, error) {
	if err := s.validateRef(ref); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Capabilities(ref.Kind).History {
		return nil, fmt.Errorf("history unsupported for kind %q: %w", ref.Kind, ErrProviderUnavailable)
	}
	return append([]Transition{}, s.history[ref]...), nil
}

func (s *stubProvider) Action(_ context.Context, op ActionOp) (ActionResult, error) {
	if err := s.validateRef(op.Ref); err != nil {
		return ActionResult{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.Capabilities(op.Ref.Kind).Action {
		return ActionResult{}, fmt.Errorf("action unsupported for kind %q: %w", op.Ref.Kind, ErrProviderUnavailable)
	}
	if op.Action == "" {
		return ActionResult{}, fmt.Errorf("action required: %w", ErrInvalid)
	}
	d, ok := s.data[op.Ref]
	if !ok {
		return ActionResult{}, fmt.Errorf("%w: %v", ErrNotFound, op.Ref)
	}
	if op.IfMatchVersion != "" && op.IfMatchVersion != s.version[op.Ref] {
		return ActionResult{}, fmt.Errorf("OCC mismatch: %w", ErrConflict)
	}
	d["last_action"] = op.Action
	for k, v := range op.Data {
		d[k] = v
	}
	s.bump(op.Ref)
	rec := s.snapshot(op.Ref)
	return ActionResult{
		Ref:     op.Ref,
		Record:  &rec,
		Data:    map[string]any{"action": op.Action},
		Version: rec.Version,
	}, nil
}

func (s *stubProvider) Validate(_ context.Context, op ValidationOp) (ValidationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	kind := op.Kind
	if kind == "" {
		kind = op.Ref.Kind
	}
	if !s.hasKind(kind) {
		return ValidationResult{}, fmt.Errorf("unknown kind %q: %w", kind, ErrInvalid)
	}
	if !s.Capabilities(kind).Validate {
		return ValidationResult{}, fmt.Errorf("validation unsupported for kind %q: %w", kind, ErrProviderUnavailable)
	}
	if op.Extras["auth"] == "missing" {
		return ValidationResult{}, fmt.Errorf("auth required: %w", ErrUnauthorized)
	}
	if op.Extras["scope"] == "closed" {
		return ValidationResult{}, fmt.Errorf("scope closed: %w", ErrForbidden)
	}
	if op.IfMatchVersion != "" && op.Current != nil && op.IfMatchVersion != op.Current.Version {
		return ValidationResult{}, fmt.Errorf("OCC mismatch: %w", ErrConflict)
	}

	switch op.Operation {
	case ValidationOperationCreate:
		title, _ := op.Data["title"].(string)
		if title == "" {
			return ValidationResult{}, fmt.Errorf("title required: %w", ErrInvalid)
		}
	case ValidationOperationUpdate:
		if _, ok := s.data[op.Ref]; !ok {
			return ValidationResult{}, fmt.Errorf("%w: %v", ErrNotFound, op.Ref)
		}
	case ValidationOperationDelete:
		if op.Ref.IsZero() {
			return ValidationResult{}, fmt.Errorf("ref required: %w", ErrInvalid)
		}
	case ValidationOperationAction:
		if op.Action == "" {
			return ValidationResult{}, fmt.Errorf("action required: %w", ErrInvalid)
		}
	case ValidationOperationTransition:
		if op.Stage == "" {
			return ValidationResult{}, fmt.Errorf("stage required: %w", ErrInvalid)
		}
	default:
		return ValidationResult{}, fmt.Errorf("operation %q unsupported: %w", op.Operation, ErrInvalid)
	}

	return ValidationResult{
		Warnings:    []ValidationIssue{{Field: "title", Code: "short", Message: "title is short"}},
		Annotations: map[string]any{"kind": string(kind)},
	}, nil
}

func (s *stubProvider) snapshot(ref Ref) Record {
	return Record{
		Ref:       ref,
		Data:      cloneMap(s.data[ref]),
		Lifecycle: s.stage[ref],
		Version:   s.version[ref],
		CreatedAt: s.created[ref],
		UpdatedAt: s.updated[ref],
	}
}

func (s *stubProvider) bump(ref Ref) {
	s.nextID++
	s.version[ref] = fmt.Sprintf("v%d", s.nextID)
	s.updated[ref] = time.Now().UTC()
}

func cloneMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func matchAll(f Filter, row map[string]any) (bool, error) {
	for _, p := range f.Predicates {
		got, present := row[p.Field]
		switch p.Op {
		case OpEqual:
			if !present || !reflect.DeepEqual(got, p.Value) {
				return false, nil
			}
		case OpNotEqual:
			if reflect.DeepEqual(got, p.Value) {
				return false, nil
			}
		case OpBefore:
			gt, ok := asTime(got)
			if !ok {
				return false, fmt.Errorf("OpBefore on non-time field %q: %w", p.Field, ErrInvalid)
			}
			vt, ok := asTime(p.Value)
			if !ok {
				return false, fmt.Errorf("OpBefore value must be time.Time: %w", ErrInvalid)
			}
			if !gt.Before(vt) {
				return false, nil
			}
		case OpAfter:
			gt, ok := asTime(got)
			if !ok {
				return false, fmt.Errorf("OpAfter on non-time field %q: %w", p.Field, ErrInvalid)
			}
			vt, ok := asTime(p.Value)
			if !ok {
				return false, fmt.Errorf("OpAfter value must be time.Time: %w", ErrInvalid)
			}
			if !gt.After(vt) {
				return false, nil
			}
		case OpIn:
			values := sliceValues(p.Value)
			if values == nil {
				return false, fmt.Errorf("OpIn requires slice value: %w", ErrInvalid)
			}
			found := false
			for _, x := range values {
				if reflect.DeepEqual(got, x) {
					found = true
					break
				}
			}
			if !found {
				return false, nil
			}
		default:
			return false, fmt.Errorf("unknown op %q: %w", p.Op, ErrInvalid)
		}
	}
	return true, nil
}

func asTime(v any) (time.Time, bool) {
	switch t := v.(type) {
	case time.Time:
		return t, true
	case string:
		parsed, err := time.Parse(time.RFC3339, t)
		return parsed, err == nil
	default:
		return time.Time{}, false
	}
}

func sliceValues(v any) []any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	out := make([]any, rv.Len())
	for i := 0; i < rv.Len(); i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out
}
