// Tests for Handler.Create + the supporting Assemble/Validate helpers.
// Covers (mode-shadow closure of the cloud/local validation drift):
//   - happy path: 6 sections in, canonical envelope out, store called
//   - missing task_id rejected with ErrInvalid up front
//   - 3-section subset allowed at create time so the review gate owns
//     required-section completeness
//   - empty / whitespace-only sections omitted from the persisted envelope
//   - FramingStripper applied per section; cloud's NoopStripper and a
//     local-like stripper both produce a valid envelope from the same
//     6-section input (cross-mode equivalence by construction)
//   - store error wrapped through to the handler caller

package designs

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeDesignStore is an in-memory DesignStore for unit tests. Mirrors
// the shape both local sqlite and cloud BFF satisfy: CreateDesign
// persists verbatim + returns a row with ID/UpdatedAt populated.
type fakeDesignStore struct {
	mu         sync.Mutex
	byTask     map[string]*Design
	createErr  error
	createSeen map[string]string // taskID -> assembled content the handler passed in
	authorSeen map[string]string // taskID -> author the handler passed in
	nextID     int
}

func newFakeStore() *fakeDesignStore {
	return &fakeDesignStore{
		byTask:     map[string]*Design{},
		createSeen: map[string]string{},
		authorSeen: map[string]string{},
	}
}

func (s *fakeDesignStore) GetDesignByTaskID(_ context.Context, taskID string) (*Design, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.byTask[taskID]
	if !ok {
		return nil, ErrNotFound
	}
	out := *d
	return &out, nil
}

func (s *fakeDesignStore) CreateDesign(_ context.Context, p StoreCreateParams) (*Design, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.createErr != nil {
		return nil, s.createErr
	}
	s.nextID++
	s.createSeen[p.TaskID] = p.AssembledContent
	s.authorSeen[p.TaskID] = p.Author
	d := &Design{
		ID:        "d-" + p.TaskID,
		TaskID:    p.TaskID,
		Status:    "draft",
		Content:   p.AssembledContent,
		Author:    p.Author,
		CreatedAt: time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC),
		UpdatedAt: time.Date(2026, 5, 29, 12, 0, 0, 0, time.UTC),
	}
	s.byTask[p.TaskID] = d
	out := *d
	return &out, nil
}

// localLikeStripper simulates plugins/weft-local/internal/inputvalidator's
// behavior: when the section text begins with "<tool_use>" framing it
// strips through the matching closing tag. We don't need fidelity here —
// just enough to demonstrate the stripper interface fires and the
// envelope is still valid.
type localLikeStripper struct{}

func (localLikeStripper) Strip(input string) FramingResult {
	const marker = "<tool_use>"
	if !strings.Contains(input, marker) {
		return FramingResult{Cleaned: input, Stripped: false}
	}
	// Remove from "<tool_use>" through the next "</tool_use>" (inclusive),
	// then trim. Mirrors the practical effect of the production stripper.
	const closer = "</tool_use>"
	start := strings.Index(input, marker)
	end := strings.Index(input, closer)
	if end < start {
		return FramingResult{Cleaned: input, Stripped: false}
	}
	cleaned := strings.TrimSpace(input[:start] + input[end+len(closer):])
	return FramingResult{Cleaned: cleaned, Stripped: true, Trigger: "tool_use"}
}

// sixGoodSections is the canonical "happy" input every test that wants
// a valid envelope reuses.
func sixGoodSections() map[string]string {
	return map[string]string{
		"problem_analysis":    "We need to validate cross-mode design parity.",
		"proposed_solution":   "Extract a shared handler with a 6-section validator.",
		"implementation_plan": "1. Types. 2. Handler. 3. Adapters. 4. Tests.",
		"technical_decisions": "Use pkg/handlers/designs to mirror the tasks pattern.",
		"testing_strategy":    "Cross-mode equivalence: NoopStripper + localLikeStripper both pass.",
		"risk_assessment":     "Gate-coupled review path NOT covered; tracked as a follow-up spike.",
	}
}

// threeSectionsCloudShape is the input the old cloud handler accepted:
// only the first three CanonicalSections. Create now accepts this shape
// and leaves required-section completeness to the review gate.
func threeSectionsCloudShape() map[string]string {
	all := sixGoodSections()
	return map[string]string{
		"problem_analysis":    all["problem_analysis"],
		"proposed_solution":   all["proposed_solution"],
		"implementation_plan": all["implementation_plan"],
	}
}

// ============================ happy path ============================

func TestCreate_HappyPath_SixSections_Persists(t *testing.T) {
	store := newFakeStore()
	h := &Handler{Store: store, Stripper: NoopStripper{}}

	res, err := h.Create(context.Background(), CreateParams{
		TaskID:   "task-1",
		Sections: sixGoodSections(),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if res.Design == nil {
		t.Fatal("Design should be populated")
	}
	if res.Design.TaskID != "task-1" {
		t.Errorf("TaskID: got %q, want task-1", res.Design.TaskID)
	}
	if !strings.Contains(res.Assembled, "<problem_analysis>") || !strings.Contains(res.Assembled, "</risk_assessment>") {
		t.Errorf("Assembled envelope missing canonical tags: %q", res.Assembled)
	}
	if got, want := store.createSeen["task-1"], res.Assembled; got != want {
		t.Errorf("store saw different content than result.Assembled\n got: %q\nwant: %q", got, want)
	}
}

func TestCreate_ThreadsSuppliedAndEmptyAuthor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		author string
	}{
		{name: "supplied", author: "agent-shared"},
		{name: "empty replay-compatible value", author: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			h := &Handler{Store: store, Stripper: NoopStripper{}}

			res, err := h.Create(context.Background(), CreateParams{
				TaskID:   "task-1",
				Author:   tc.author,
				Sections: sixGoodSections(),
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if got := store.authorSeen["task-1"]; got != tc.author {
				t.Fatalf("store author = %q, want %q", got, tc.author)
			}
			if got := res.Design.Author; got != tc.author {
				t.Fatalf("result author = %q, want %q", got, tc.author)
			}
		})
	}
}

// ============================ validation ============================

func TestCreate_MissingTaskID(t *testing.T) {
	h := &Handler{Store: newFakeStore()}
	_, err := h.Create(context.Background(), CreateParams{Sections: sixGoodSections()})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestCreate_MissingContent(t *testing.T) {
	h := &Handler{Store: newFakeStore()}
	_, err := h.Create(context.Background(), CreateParams{TaskID: "task-1"})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestCreate_MissingStore(t *testing.T) {
	h := &Handler{}
	_, err := h.Create(context.Background(), CreateParams{TaskID: "task-1", Sections: sixGoodSections()})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for missing Store, got %v", err)
	}
}

// ======================= validation-drift closure =======================

func TestCreate_ThreeSectionSubset_Allowed_ReviewGateOwnsCompleteness(t *testing.T) {
	store := newFakeStore()
	h := &Handler{Store: store, Stripper: NoopStripper{}}

	res, err := h.Create(context.Background(), CreateParams{
		TaskID:   "task-1",
		Sections: threeSectionsCloudShape(),
	})
	if err != nil {
		t.Fatalf("Create should allow missing sections for review gate enforcement: %v", err)
	}
	if res == nil || res.Design == nil {
		t.Fatalf("Create returned nil result: %+v", res)
	}
	if got, want := store.createSeen["task-1"], res.Assembled; got != want {
		t.Errorf("store saw different content than result.Assembled\n got: %q\nwant: %q", got, want)
	}
	if strings.Contains(res.Assembled, "<technical_decisions>") {
		t.Errorf("assembled envelope should not synthesize missing sections: %q", res.Assembled)
	}
}

func TestCreate_EmptySectionsOmittedFromPersistedContent(t *testing.T) {
	store := newFakeStore()
	sections := sixGoodSections()
	sections["technical_decisions"] = "   "
	sections["testing_strategy"] = ""
	sections["risk_assessment"] = "\n\t  "
	h := &Handler{Store: store, Stripper: NoopStripper{}}

	res, err := h.Create(context.Background(), CreateParams{TaskID: "task-1", Sections: sections})
	if err != nil {
		t.Fatalf("Create should omit empty sections and allow review gate enforcement: %v", err)
	}
	if strings.Contains(res.Assembled, "<technical_decisions>") ||
		strings.Contains(res.Assembled, "<testing_strategy>") ||
		strings.Contains(res.Assembled, "<risk_assessment>") {
		t.Errorf("assembled envelope should omit empty sections: %q", res.Assembled)
	}
}

func TestCreate_AllEmptySectionsRejectedAsMissingContent(t *testing.T) {
	h := &Handler{Store: newFakeStore(), Stripper: NoopStripper{}}
	sections := map[string]string{
		"problem_analysis":    " ",
		"proposed_solution":   "\n",
		"implementation_plan": "\t",
	}

	_, err := h.Create(context.Background(), CreateParams{TaskID: "task-1", Sections: sections})
	if err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty assembled content, got %v", err)
	}
}

// ======================= cross-mode equivalence =======================

func TestCreate_CrossModeEquivalence_StrippersProduceSameEnvelope(t *testing.T) {
	// Equivalence guarantee: a 6-section input with NO embedded framing
	// produces the SAME canonical envelope under cloud's NoopStripper
	// and under the local-like stripper. This is the cross-mode
	// behavioral guarantee the shared handler exists to provide.
	sections := sixGoodSections()

	noopStore := newFakeStore()
	noopH := &Handler{Store: noopStore, Stripper: NoopStripper{}}
	noopRes, err := noopH.Create(context.Background(), CreateParams{TaskID: "task-1", Sections: sections})
	if err != nil {
		t.Fatalf("noop: %v", err)
	}

	localStore := newFakeStore()
	localH := &Handler{Store: localStore, Stripper: localLikeStripper{}}
	localRes, err := localH.Create(context.Background(), CreateParams{TaskID: "task-1", Sections: sections})
	if err != nil {
		t.Fatalf("local-like: %v", err)
	}

	if noopRes.Assembled != localRes.Assembled {
		t.Errorf("assembled envelopes diverge between strippers — equivalence broken\nnoop:  %q\nlocal: %q", noopRes.Assembled, localRes.Assembled)
	}
}

func TestCreate_LocalLikeStripperRemovesFraming(t *testing.T) {
	// When an embedded <tool_use>...</tool_use> framing bleeds into a
	// section value (a real-world bug in the framing-strip path),
	// the local-like stripper removes it BEFORE the tag
	// wrap, so the canonical envelope is clean. Cloud's NoopStripper
	// would persist the framing verbatim — a separate gap that adopting
	// the local stripper in cloud will close later (tracked in a
	// follow-up task; OUT OF SCOPE for this change).
	sections := sixGoodSections()
	sections["problem_analysis"] = "We need to validate cross-mode parity.<tool_use>\n  name: harness\n</tool_use>"
	store := newFakeStore()
	h := &Handler{Store: store, Stripper: localLikeStripper{}}

	res, err := h.Create(context.Background(), CreateParams{TaskID: "task-1", Sections: sections})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if strings.Contains(res.Assembled, "<tool_use>") {
		t.Errorf("assembled envelope still contains tool_use framing: %q", res.Assembled)
	}
	if !strings.Contains(res.Assembled, "We need to validate cross-mode parity.") {
		t.Errorf("assembled envelope should retain section prose: %q", res.Assembled)
	}
}

// ======================== legacy content path ========================

func TestCreate_StoreError_PropagatesUnchanged(t *testing.T) {
	store := newFakeStore()
	storeErr := errors.New("simulated store failure")
	store.createErr = storeErr
	h := &Handler{Store: store, Stripper: NoopStripper{}}

	_, err := h.Create(context.Background(), CreateParams{TaskID: "task-1", Sections: sixGoodSections()})
	if err == nil {
		t.Fatal("expected store error to propagate")
	}
	if !errors.Is(err, storeErr) {
		t.Errorf("error should wrap store error: %v", err)
	}
}

// ============================ helper assertions ============================

func TestValidateAssembled_EmptyRejected(t *testing.T) {
	if err := ValidateAssembled(""); err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for empty content, got %v", err)
	}
	if err := ValidateAssembled("   \n\t   "); err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid for whitespace content, got %v", err)
	}
}

func TestAssembleSections_DeterministicOrder(t *testing.T) {
	// Map iteration is randomized in Go; the assembled envelope MUST
	// preserve CanonicalSections order so test fixtures and downstream
	// renderers are deterministic.
	sections := map[string]string{
		"risk_assessment":     "r",
		"implementation_plan": "i",
		"problem_analysis":    "p",
		"proposed_solution":   "s",
		"technical_decisions": "t",
		"testing_strategy":    "ts",
	}
	got := AssembleSections(sections, NoopStripper{})
	wantOrder := []string{
		"<problem_analysis>", "<proposed_solution>", "<implementation_plan>",
		"<technical_decisions>", "<testing_strategy>", "<risk_assessment>",
	}
	lastIdx := -1
	for _, tag := range wantOrder {
		idx := strings.Index(got, tag)
		if idx < 0 {
			t.Fatalf("missing tag %s in %q", tag, got)
		}
		if idx <= lastIdx {
			t.Errorf("tag %s appears out of canonical order in %q", tag, got)
		}
		lastIdx = idx
	}
}
