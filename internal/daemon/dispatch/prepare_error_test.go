package dispatch

import "testing"

func TestPrepareDispatchPoolFailureReturnsNil(t *testing.T) {
	for _, placement := range []string{"", "pool"} {
		p, err := NewService(Deps{}).PrepareDispatch(t.Context(), DispatchInput{Placement: placement}, ConfigSnapshot{})
		if err == nil {
			t.Fatal("fixture must refuse unconfigured queue")
		}
		if p != nil {
			t.Fatalf("failed pool preparation returned partial value: %+v", p)
		}
	}
}
