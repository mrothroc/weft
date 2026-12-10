package service

import (
	"context"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

type fixedDesignAuthorReader struct {
	design *model.Design
}

func (r fixedDesignAuthorReader) GetDesignByTaskID(context.Context, string) (*model.Design, error) {
	return r.design, nil
}

func TestEvaluateClaimAuthorship_ForwardsCallerWaiver(t *testing.T) {
	svc := NewTaskService(TaskServiceDeps{
		Claim: ClaimPolicyPorts{DesignAuthors: fixedDesignAuthorReader{design: &model.Design{
			TaskID: "t1",
			Status: string(model.DesignStatusApproved),
			Author: "design-author",
		}}},
	}, WithClaimAuthorshipEnforcement())

	res, err := svc.evaluateClaimAuthorship(
		context.Background(),
		&model.Task{ID: "t1"},
		"implementer",
		ClaimWaiver{Actor: "release-manager", Reason: "author unavailable"},
	)
	if err != nil {
		t.Fatalf("evaluateClaimAuthorship: %v", err)
	}
	if !res.Allow || res.Outcome != "WAIVED" {
		t.Fatalf("result=%+v, want allowed WAIVED outcome", res)
	}
}
