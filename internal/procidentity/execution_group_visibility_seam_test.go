package procidentity

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

func TestScopedGroupVisibilityProcView(t *testing.T) {
	leader := execproc.ProcessIdentity{PID: 42, Group: 42, Birth: "leader-birth", Zombie: true}
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: leader})
	for _, tc := range []struct {
		name          string
		complete      bool
		visibilityErr error
		live          bool
		wantError     bool
	}{
		{name: "complete zombie group", complete: true},
		{name: "restricted zombie group", wantError: true},
		{name: "unknown zombie visibility", visibilityErr: errors.New("mountinfo unreadable"), wantError: true},
		{name: "proof with error is unknown", complete: true, visibilityErr: errors.New("ambiguous mountinfo"), wantError: true},
		{name: "visible live group", live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := leader
			row.Zombie = !tc.live
			existsCalls, visibilityCalls := 0, 0
			err := scopedGroupVisibilityWithProcView(ctx, []execproc.ProcessIdentity{row}, func(group int) error {
				existsCalls++
				if group != leader.Group {
					t.Fatalf("wrong existence group: %d", group)
				}
				return nil
			}, func(context.Context) (bool, error) {
				visibilityCalls++
				return tc.complete, tc.visibilityErr
			})
			if tc.wantError {
				if err == nil || !strings.Contains(err.Error(), "owned process group remains outside the visible live census") {
					t.Fatalf("restricted or unknown view did not retain existing refusal: %v", err)
				}
				if existsCalls != 1 {
					t.Fatalf("restricted view bypassed existence check: %d", existsCalls)
				}
			} else if err != nil {
				t.Fatalf("visible group incorrectly refused: %v", err)
			}
			if tc.live && (existsCalls != 0 || visibilityCalls != 0) {
				t.Fatal("visible live group required extra visibility proof")
			}
		})
	}
}

func TestScopedGroupVisibilityHidepidArm(t *testing.T) {
	leader := execproc.ProcessIdentity{PID: 42, Group: 42, Birth: "leader-birth", Zombie: true}
	ctx := execproc.WithProcessCensusScope(t.Context(), execproc.ProcessCensusScope{Leader: leader})
	for _, options := range []string{"hidepid=1", "hidepid=2", "hidepid=invisible", "hidepid=noaccess", "hidepid=ptraceable"} {
		t.Run(options, func(t *testing.T) {
			err := scopedGroupVisibilityWithProcView(ctx, []execproc.ProcessIdentity{leader}, func(int) error { return nil }, func(ctx context.Context) (bool, error) {
				return readProcViewComplete(ctx, func(path string) ([]byte, error) {
					if path != "/proc/self/mountinfo" {
						t.Fatalf("unexpected proof path: %s", path)
					}
					return []byte("29 23 0:26 / /proc rw - proc proc rw," + options + "\n"), nil
				})
			})
			if err == nil || err.Error() != "owned process group remains outside the visible live census" {
				t.Fatalf("restrictive mount bypassed group visibility refusal: %v", err)
			}
		})
	}
}

func TestReadProcViewCompleteError(t *testing.T) {
	cause := errors.New("mountinfo unreadable")
	complete, err := readProcViewComplete(t.Context(), func(string) ([]byte, error) { return nil, cause })
	if complete || !errors.Is(err, cause) {
		t.Fatalf("failed read proved visibility: complete=%v err=%v", complete, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	complete, err = readProcViewComplete(ctx, func(string) ([]byte, error) { t.Fatal("cancelled proof read mountinfo"); return nil, nil })
	if complete || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled proof succeeded: complete=%v err=%v", complete, err)
	}
}
