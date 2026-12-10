package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/designtransition"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	review "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type structuralReceiptStore struct {
	storage.ReviewResultStore
	recorded model.CreateReviewResult
	err      error
}

func (s *structuralReceiptStore) CreateReviewResult(_ context.Context, r model.CreateReviewResult) (*model.ReviewResult, error) {
	s.recorded = r
	return &model.ReviewResult{TaskID: r.TaskID, Verdict: r.Verdict, EvidenceJSON: r.EvidenceJSON, FindingsJSON: r.FindingsJSON}, s.err
}

func TestRecordStructuralDesignReviewScorelessSnapshot(t *testing.T) {
	store := &structuralReceiptStore{}
	d := &model.Design{ID: "design-fixture", TaskID: "task-fixture", Content: "snapshot", Status: "draft", UpdatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	r := &review.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: review.StructuralPreconditionPassed, ChecksRun: []string{"fixture-check"}, CheckResults: []review.StructuralCheck{{Name: "fixture-check", Completed: true}}, Findings: []review.Finding{}}
	result, err := NewReviewResultService(store).RecordStructuralDesignReview(context.Background(), d, r)
	if err != nil {
		t.Fatal(err)
	}
	if store.recorded.Score != 0 || store.recorded.Content != "" || store.recorded.Tags != "" || store.recorded.Title != "" {
		t.Fatalf("score defaults acquired: %+v", store.recorded)
	}
	var receipt StructuralDesignReceipt
	if err = json.Unmarshal([]byte(result.EvidenceJSON), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Kind != "design_structural_review" || receipt.Version != 1 || receipt.DesignID != d.ID || receipt.ContentSHA != review.DesignContentSHA(d.Content) || receipt.DesignUpdatedAt == "" {
		t.Fatalf("unbound receipt: %+v", receipt)
	}
	var wire map[string]any
	if err = json.Unmarshal([]byte(result.EvidenceJSON), &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire["score"]; ok {
		t.Fatal("stored content score")
	}
	store.err = errors.New("recording failed")
	if _, err = NewReviewResultService(store).RecordStructuralDesignReview(context.Background(), d, r); !errors.Is(err, store.err) {
		t.Fatalf("recording error swallowed: %v", err)
	}
}

func TestDesignReviewScoreRejectsMarkedStructuralApproval(t *testing.T) {
	attest, store, _, design, command := attestationFixture(t, model.TaskStatusDesignReady)
	svc := NewDesignService(store, WithReviewResultStore(store))
	evidence, err := designtransition.Evidence(context.Background(), svc.approvalPorts(), design)
	if err != nil {
		t.Fatal(err)
	}
	result, err := designtransition.ReviewCleanGate(context.Background(), evidence)
	if err != nil || result.Passed {
		t.Fatalf("structural-only permission: %+v / %v", result, err)
	}
	out, err := attest.Attest(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	evidence, err = designtransition.Evidence(context.Background(), svc.approvalPorts(), out.Design)
	if err != nil {
		t.Fatal(err)
	}
	result, err = designtransition.ReviewCleanGate(context.Background(), evidence)
	if err != nil || !result.Passed {
		t.Fatalf("independent verdict refused: %+v / %v", result, err)
	}
}

func TestRecordStructuralDesignReviewRefusesTypedNilStore(t *testing.T) {
	var store *structuralReceiptStore
	designs := NewDesignService(nil, WithReviewResultStore(store))
	if designs.ReviewResultStore() == nil {
		t.Fatal("fixture must exercise a typed-nil interface")
	}
	recorder := NewReviewResultService(designs.ReviewResultStore())
	if _, err := recorder.RecordStructuralDesignReview(context.Background(), nil, nil); err == nil || err.Error() != "structural review result store is required" {
		t.Fatalf("typed-nil recorder did not refuse missing storage: %v", err)
	}
}

func TestRecordStructuralDesignReviewRefusesMissingIdentity(t *testing.T) {
	for _, field := range []string{"design.ID", "design.TaskID"} {
		for _, value := range []string{"", " \t"} {
			t.Run(field+"/"+value, func(t *testing.T) {
				calls := 0
				store := &mockReviewResultStore{createFn: func(context.Context, model.CreateReviewResult) (*model.ReviewResult, error) {
					calls++
					return &model.ReviewResult{}, nil
				}}
				d := &model.Design{ID: "design", TaskID: "task", Content: "bytes", UpdatedAt: time.Now()}
				if field == "design.ID" {
					d.ID = value
				} else {
					d.TaskID = value
				}
				r := &review.StructuralDesignReviewResult{ReviewScope: "structural", ReviewMethod: "rule_based", ApprovalRequired: true, Disposition: review.StructuralPreconditionPassed, ChecksRun: []string{"check"}, CheckResults: []review.StructuralCheck{{Name: "check", Completed: true}}}
				got, err := NewReviewResultService(store).RecordStructuralDesignReview(context.Background(), d, r)
				if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), field) || got != nil || calls != 0 {
					t.Fatalf("missing %s must refuse before writes: result=%+v err=%v writes=%d", field, got, err, calls)
				}
			})
		}
	}
}

func TestNewReviewResultServiceSkipsNilOptions(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Errorf("nil option panicked: %v", recovered)
		}
	}()
	store := &structuralReceiptStore{}
	called := false
	svc := NewReviewResultService(store, nil, func(s *ReviewResultService) { called = true }, nil)
	if !called || svc.store != store {
		t.Fatal("non-nil option or dependency lost")
	}
}

type typedNilDesignDependency struct{ storage.DesignStore }
type typedNilReleaseDependency struct{ storage.ReleaseStore }

func TestReviewResultOptionsNormalizeTypedNilStores(t *testing.T) {
	var ds *typedNilDesignDependency
	var rs *typedNilReleaseDependency
	svc := NewReviewResultService(nil, WithDesignStore(ds), WithReleaseStore(rs))
	if svc.designStore != nil || svc.releaseStore != nil {
		t.Fatalf("typed-nil optional stores retained: design=%v release=%v", svc.designStore, svc.releaseStore)
	}
	design := &typedNilDesignDependency{}
	release := &typedNilReleaseDependency{}
	svc = NewReviewResultService(nil, WithDesignStore(design), WithReleaseStore(release))
	if svc.designStore != design || svc.releaseStore != release {
		t.Fatal("non-nil optional stores lost")
	}
}

type designEvidencePorts struct {
	storage.DesignStore
	storage.DesignAttestationReader
	storage.DesignApprovalGrandfatherReader
}
type injectedReviewReader struct {
	storage.ReviewResultStore
	calls int
}

func (r *injectedReviewReader) GetReviewResult(ctx context.Context, id string) (*model.ReviewResult, error) {
	r.calls++
	return r.ReviewResultStore.GetReviewResult(ctx, id)
}
func TestDesignServiceTransitionEvidenceUsesInjectedReviewStore(t *testing.T) {
	attest, store, _, _, command := attestationFixture(t, model.TaskStatusDesignReady)
	out, err := attest.Attest(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	ports := &designEvidencePorts{DesignStore: store, DesignAttestationReader: store, DesignApprovalGrandfatherReader: store}
	if _, ok := any(ports).(storage.ReviewResultStore); ok {
		t.Fatal("fixture exposes review store")
	}
	reviews := &injectedReviewReader{ReviewResultStore: store}
	evidence, err := designtransition.Evidence(context.Background(), NewDesignService(ports, WithReviewResultStore(reviews)).approvalPorts(), out.Design)
	if err != nil {
		t.Fatalf("injected review port ignored: %v", err)
	}
	result, err := designtransition.ReviewCleanGate(context.Background(), evidence)
	if err != nil || !result.Passed || reviews.calls != 1 {
		t.Fatalf("injected evidence not used: %+v / %v calls=%d", result, err, reviews.calls)
	}
	if _, err := designtransition.Evidence(context.Background(), NewDesignService(ports).approvalPorts(), out.Design); err == nil {
		t.Fatal("missing reviews did not fail closed")
	}
}
