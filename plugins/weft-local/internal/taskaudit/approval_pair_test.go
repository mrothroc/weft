package taskaudit

import (
	"errors"
	"testing"
)

func TestApprovalPair(t *testing.T) {
	for _, pair := range []ApprovalPair{{ApprovedBy: "one"}, {Reason: "one"}} {
		_, err := pair.Normalize("who", "why")
		var incomplete *IncompleteApprovalPairError
		if !errors.As(err, &incomplete) || err.Error() != "who and why are both required together" {
			t.Fatalf("half pair: %v", err)
		}
	}
	pair, err := (ApprovalPair{ApprovedBy: " owner ", Reason: " reason "}).Normalize("who", "why")
	if err != nil {
		t.Fatal(err)
	}
	got := pair.Entry("fixture")["fixture"]
	if got.ApprovedBy != "owner" || got.Reason != "reason" {
		t.Fatalf("approval entry = %+v", got)
	}
}
