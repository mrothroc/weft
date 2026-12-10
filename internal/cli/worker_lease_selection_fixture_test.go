package cli

import (
	"encoding/json"
	"io"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func fixtureWorkerLeaseSelection(t *testing.T, body io.Reader) daemonproto.WorkerLeaseParams {
	t.Helper()
	var raw json.RawMessage
	if err := json.NewDecoder(body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	selection, err := daemonproto.DecodeWorkerLeaseParamsForRecovery(raw)
	if err != nil {
		t.Fatal(err)
	}
	return selection
}
