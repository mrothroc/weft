package transport

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
)

// errorWireEvidence never participates in JSON or diagnostic formatting.
type errorWireEvidence struct {
	raw       []byte
	requestID string
	digest    [sha256.Size]byte
	validated bool
}

// CaptureResponseErrorWire attaches an owned, bounded original response to an
// error received by the existing frame reader. Capture alone grants no trust.
// The receiver supplies the pending request's delivery identity.
func (e *ProtocolError) CaptureResponseErrorWire(raw []byte, requestID string) {
	if e == nil {
		return
	}
	e.evidence = errorWireEvidence{}
	if len(raw) == 0 || len(raw) > DefaultMaxFrameBytes || requestID == "" {
		return
	}
	e.evidence.raw = bytes.Clone(raw)
	e.evidence.requestID = requestID
}

// CopyValidatedErrorEvidence preserves authority evidence across safe copies.
// For captured originals the host supplies its strict, neutral envelope
// validator. Existing validated evidence needs no validator. The raw snapshot
// is consumed on either outcome; map-only errors can never acquire evidence.
// Changing Code or Details invalidates evidence; Message is diagnostic-only.
func (e *ProtocolError) CopyValidatedErrorEvidence(dst *ProtocolError, validate func([]byte, string) bool) {
	if dst == nil || e == nil || dst == e {
		return
	}
	dst.evidence = errorWireEvidence{}
	// Provenance is independent of authority and must survive any safe copy.
	dst.pluginOrigin = e.pluginOrigin
	raw, id := e.evidence.raw, e.evidence.requestID
	e.evidence.raw = nil
	e.evidence.requestID = ""
	digest, valid := e.evidence.digest, e.HasValidatedErrorEvidence()
	if len(raw) != 0 {
		valid = false
		if validate != nil && validate(raw, id) {
			var response Response
			decoder := json.NewDecoder(bytes.NewReader(raw))
			decoder.UseNumber()
			if decoder.Decode(&response) == nil && response.RequestID == id && response.Type == TypeResponse && response.Error != nil {
				var extra any
				if decoder.Decode(&extra) == io.EOF {
					digest, valid = errorAuthorityDigest(response.Error)
				}
			}
		}
	}
	if !valid {
		return
	}
	source, sourceOK := errorAuthorityDigest(e)
	target, targetOK := errorAuthorityDigest(dst)
	if sourceOK && targetOK && source == digest && target == digest {
		dst.evidence.digest, dst.evidence.validated = digest, true
	}
}

// HasValidatedErrorEvidence checks that current authority data still matches
// the strictly validated original. Public Details maps may have been mutated.
func (e *ProtocolError) HasValidatedErrorEvidence() bool {
	if e == nil || !e.evidence.validated {
		return false
	}
	digest, ok := errorAuthorityDigest(e)
	return ok && digest == e.evidence.digest
}

func errorAuthorityDigest(e *ProtocolError) (digest [sha256.Size]byte, ok bool) {
	// Embedded values can contain failing custom marshalers. They cannot confer
	// authority, and their panic/error values must never become diagnostics.
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	raw, err := json.Marshal(struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	}{e.Code, e.Details})
	if err != nil {
		return digest, false
	}
	return sha256.Sum256(raw), true
}

// GoString prevents verbose formatting from exposing captured private bytes or
// fingerprints. Ordinary Error rendering retains its existing contract.
func (e ProtocolError) GoString() string { return "transport.ProtocolError{diagnostic omitted}" }

// String also covers value copies, whose pointer-only Error method is absent.
// Formatting must not fall back to reflecting the private wire snapshot.
func (e ProtocolError) String() string { return e.Code + ": " + e.Message }
