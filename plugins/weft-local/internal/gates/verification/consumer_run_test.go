package verification

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestBinaryConsumerBudget(t *testing.T) {
	in := binaryFixture(t, strings.Replace(consumerPolicy, "2s", "1m", 1))
	changeA(t, in)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	g := BuildTestGate{testRunner: func(context.Context, execproc.Spec) execproc.Result {
		t.Fatal("launched below floor")
		return execproc.Result{}
	}}
	ev, err := g.Evaluate(ctx, in)
	if err != nil || !ev.Blocked || len(ev.Findings) == 0 || ev.Findings[0].Category != "consumer_budget_insufficient" || !strings.Contains(ev.BlockReason(), "./b") {
		t.Fatal(ev, err)
	}
}

func TestBinaryConsumerEvents(t *testing.T) {
	const start = `{"Action":"start","Package":"example.org/binary/b"}
{"Action":"run","Package":"example.org/binary/b","Test":"TestBinary"}
`
	const end = `{"Action":"pass","Package":"example.org/binary/b"}
`
	terminal := func(action string) string {
		return fmt.Sprintf("{\"Action\":%q,\"Package\":\"example.org/binary/b\",\"Test\":\"TestBinary\"}\n", action)
	}
	for _, tc := range []struct {
		name, body, filter string
		pass               bool
	}{
		{"pass", start + terminal("pass") + end, "", true},
		{"parent", start + terminal("pass") + end, "/child", false},
		{"skip", start + terminal("skip") + end, "", false},
		{"partial", start + terminal("pass"), "", false},
		{"empty", end, "", false},
		{"bad", "broken\n" + start + terminal("pass") + end, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := binaryFixture(t, strings.Replace(consumerPolicy, "Binary$", "Binary$"+tc.filter, 1))
			writeFile(t, filepath.Join(in.Root, "a/data"), "changed")
			calls := 0
			g := BuildTestGate{testRunner: func(ctx context.Context, s execproc.Spec) execproc.Result {
				calls++
				if !s.ReplaceEnv || !slices.Contains(s.Env, "GOENV=off") || !slices.Contains(s.Env, "GOFLAGS=") {
					t.Fatal("unsafe environment")
				}
				if calls == 2 {
					for _, b := range []byte(tc.body) {
						if _, err := s.StdoutTee.Write([]byte{b}); err != nil {
							t.Fatal(err)
						}
					}
				}
				return execproc.Result{Class: execproc.Success}
			}}
			ev, err := g.Evaluate(t.Context(), in)
			if err != nil || calls != 2 || ev.CheckSucceeded != tc.pass || ev.Blocked == tc.pass {
				t.Fatal(err, calls, ev)
			}
		})
	}
}
