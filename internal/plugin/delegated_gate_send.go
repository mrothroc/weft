package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/jsonstrict"
	wefttransport "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/redaction"
)

type delegatedGateSender interface {
	sendDelegatedGate(context.Context, *Request, wefttransport.GateCredentialReader, func() error) (*Response, error)
}

type delegatedGateSend struct {
	reader   wefttransport.GateCredentialReader
	validate func() error
}

func (t *StdioTransport) sendDelegatedGate(ctx context.Context, req *Request, reader wefttransport.GateCredentialReader, validate func() error) (*Response, error) {
	return t.sendPrepared(ctx, req, nil, &delegatedGateSend{reader: reader, validate: validate})
}

func workerSessionUnavailable() (*Response, error) {
	return nil, wefttransport.GateCredentialUnavailable()
}

func readDelegatedGateCredential(ctx context.Context, source wefttransport.GateCredentialReader) (*wefttransport.GateExecutionCredential, time.Time, context.Context, error) {
	if source == nil {
		return nil, time.Time{}, nil, wefttransport.GateCredentialUnavailable()
	}
	credential, deadline, authority, err := source(ctx)
	if errors.Is(err, executor.ErrLeaseLost) {
		return nil, time.Time{}, nil, errors.Join(wefttransport.GateCredentialUnavailable(), err)
	}
	if err != nil {
		return nil, time.Time{}, nil, err
	}
	if credential == nil || authority == nil || authority.Err() != nil || !time.Now().Before(deadline) {
		return nil, time.Time{}, nil, wefttransport.GateCredentialUnavailable()
	}
	return credential, deadline, authority, nil
}

// Refuse a literal collision in the request itself and in decoded JSON text.
// The transport never repairs evidence or treats it as credential metadata.
func refuseCredentialInGateFields(req *Request, credential *wefttransport.GateExecutionCredential) error {
	if credential == nil {
		return nil
	}
	matcher := redaction.New(credential.Token())
	collision := &ProtocolError{Code: "INVALID_PARAMS", Message: "ordinary gate fields contain a delegated credential"}
	if redaction.ValidateGenerated(matcher, req.Type, req.Component, req.Method, req.RequestID, req.Deadline, credential.TaskID(), string(req.Params)) != nil {
		return collision
	}
	decoder := json.NewDecoder(bytes.NewReader(req.Params))
	decoder.UseNumber()
	for {
		field, err := decoder.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return &ProtocolError{Code: "INVALID_PARAMS", Message: "invalid gate parameters"}
		}
		if text, ok := field.(string); ok && redaction.ValidateGenerated(matcher, text) != nil {
			return collision
		}
	}
}

func validateDelegatedGateIdentity(name string, params json.RawMessage) error {
	fields, err := jsonstrict.Object(params, gateRequestIdentityKeys, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
	var wireName string
	if err != nil || json.Unmarshal(fields["gate_name"], &wireName) != nil || wireName != name {
		return &ProtocolError{Code: "INVALID_PARAMS", Message: "delegated request gate identity does not match the routed gate"}
	}
	return nil
}
