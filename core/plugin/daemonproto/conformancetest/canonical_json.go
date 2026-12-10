package conformancetest

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// digestVectors were captured from the existing Go implementation before extraction.
// They pin its encoding/json profile, including lexically distinct numbers.
//
//go:embed testdata/digest_vectors.json
var digestVectors []byte

//go:embed testdata/receipt_vectors.json
var receiptVectors []byte

// RunCanonicalJSON checks the shared canonical-JSON and dispatch digest vectors.
func RunCanonicalJSON(t *testing.T) {
	t.Helper()
	var vectors []struct{ Input, Canonical, Digest string }
	if err := json.Unmarshal(digestVectors, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("missing canonical JSON vectors")
	}
	for i, v := range vectors {
		t.Run("canonical-json-"+strconv.Itoa(i), func(t *testing.T) {
			sum := sha256.Sum256([]byte(v.Canonical))
			if hex.EncodeToString(sum[:]) != v.Digest {
				t.Fatal("golden canonical bytes and digest disagree")
			}
			for _, input := range []string{v.Input, v.Canonical} {
				got, err := daemonproto.DispatchRequestDigest(json.RawMessage(input))
				if err != nil || got != v.Digest {
					t.Fatalf("canonical JSON profile changed: digest=%s error=%v", got, err)
				}
			}
		})
	}
	t.Run("receipt-digest-vectors", runReceiptDigests)
}

func runReceiptDigests(t *testing.T) {
	var vectors []struct {
		Binding          daemonproto.DispatchLifecycleBinding `json:"binding"`
		Command          daemonproto.DispatchLifecycleCommand `json:"command"`
		RequestDigest    string                               `json:"request_digest"`
		CommandDigest    string                               `json:"command_digest"`
		AcceptanceDigest string                               `json:"acceptance_digest"`
	}
	if err := json.Unmarshal(receiptVectors, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("missing receipt vectors")
	}
	for _, v := range vectors {
		command, err := daemonproto.DispatchLifecycleCommandDigest(v.Binding, v.Command)
		if err != nil || command != v.CommandDigest {
			t.Fatalf("command digest profile changed: %v", err)
		}
		acceptance, err := daemonproto.DispatchAcceptanceDigest(v.Binding, v.RequestDigest)
		if err != nil || acceptance != v.AcceptanceDigest {
			t.Fatalf("acceptance digest profile changed: %v", err)
		}
	}
}
