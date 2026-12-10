package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"wefthq.dev/weft/internal/redaction"
)

// SSEEvent represents a parsed Server-Sent Event.
type SSEEvent struct {
	Type string          `json:"type"` // "phase_start", "finding", "progress", "done"
	Data json.RawMessage `json:"data"`
}

// SSEProgress represents progress data from an SSE event.
type SSEProgress struct {
	Percentage int    `json:"percentage"`
	Message    string `json:"message"`
}

// SSEFinding represents a finding from an SSE event.
type SSEFinding struct {
	Severity string `json:"severity"`
	Category string `json:"category"`
	Message  string `json:"message"`
}

// SSECallback is called for each SSE event during streaming.
type SSECallback func(event SSEEvent)

// SendStream sends a streaming request and processes SSE events.
// The callback is invoked for each intermediate event.
// The final Response is returned from the "done" event.
func (t *HTTPTransport) SendStream(ctx context.Context, req *Request, callback SSECallback) (response *Response, resultErr error) {
	if t.requestAdmission != nil {
		if err := t.requestAdmission(req); err != nil {
			return nil, err
		}
	}
	ctx, cancel := t.requestContext(ctx)
	defer cancel()
	if err := refusePrivateHTTP(ctx); err != nil {
		return nil, err
	}
	if err := refuseHTTPTaskToken(); err != nil {
		return nil, err
	}
	_, admissionErr := requestSecretInventory(req, os.Environ())
	if admissionErr != nil {
		return nil, admissionErr
	}
	defer func() { response, resultErr = sanitizePluginIngress(redaction.Issued.Matcher(), response, resultErr) }()
	if progress := ProgressFromContext(ctx); progress != nil {
		ctx = WithProgress(ctx, func(message string) { progress(redactSecretValues(redaction.Issued.Matcher(), message)) })
	}
	// Only recognized diagnostic records are sanitized. Findings and successful
	// result payloads remain the plugin's opaque data.
	originalCallback := callback
	if originalCallback != nil {
		callback = func(event SSEEvent) {
			if event.Type == "progress" {
				if safe, ok := sanitizeDiagnosticValue(redaction.Issued.Matcher(), event.Data); ok {
					if encoded, err := json.Marshal(safe); err == nil {
						event.Data = encoded
					}
				} else {
					// Malformed diagnostic text still receives exact-value
					// redaction; it remains a non-fatal progress record.
					event.Data = json.RawMessage(redactSecretValues(redaction.Issued.Matcher(), string(event.Data)))
				}
			}
			originalCallback(event)
		}
	}
	params, _ := json.Marshal(req.Params)

	path := t.endpoint + "/" + req.Component + "/evaluate/stream"
	httpReq, err := http.NewRequestWithContext(ctx, "POST", path, bytes.NewReader(params))
	if err != nil {
		return nil, fmt.Errorf("creating stream request: %w", err)
	}

	httpReq.Header.Set("Content-Type", "application/json")
	if req.RequestID != "" {
		httpReq.Header.Set("X-Request-ID", req.RequestID)
	}

	t.applyRequestAuth(ctx, httpReq)
	httpResp, err := t.client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("sending stream request: %w", err)
	}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		body, err := io.ReadAll(httpResp.Body)
		if err != nil {
			return nil, fmt.Errorf("reading stream error response: %w", err)
		}
		code := httpStatusToErrorCode[httpResp.StatusCode]
		if code == "" {
			code = fmt.Sprintf("HTTP_%d", httpResp.StatusCode)
		}
		return nil, &ProtocolError{
			Code:    code,
			Message: string(body),
		}
	}

	return parseSSEStream(ctx, httpResp.Body, req.RequestID, callback)
}

// parseSSEStream reads SSE events from a reader.
//
// Progress frames are decoded only far enough to route a message through any
// plugin.WithProgress callback attached to the request context. All other event
// payloads remain owned by the streaming plugin and are surfaced unchanged to
// the SSECallback. The terminal "done" frame is the only frame decoded into the
// plugin protocol Response envelope.
func parseSSEStream(ctx context.Context, r io.Reader, requestID string, callback SSECallback) (*Response, error) {
	scanner := bufio.NewScanner(r)
	var eventType string

	progressFn := ProgressFromContext(ctx)

	for scanner.Scan() {
		line := scanner.Text()

		if strings.HasPrefix(line, "event: ") {
			eventType = strings.TrimPrefix(line, "event: ")
			continue
		}

		if strings.HasPrefix(line, "data: ") {
			data := strings.TrimPrefix(line, "data: ")

			event := SSEEvent{
				Type: eventType,
				Data: json.RawMessage(data),
			}

			if eventType == "progress" {
				// Decode only the generic message field. Decode failure
				// is non-fatal — the raw frame still goes to the callback
				// below so malformed progress data cannot break the stream.
				if progressFn != nil {
					var p SSEProgress
					if err := json.Unmarshal([]byte(data), &p); err == nil && p.Message != "" {
						progressFn(p.Message)
					}
				}
				if callback != nil {
					callback(event)
				}
				eventType = "" // reset for next event
				continue
			}

			if eventType == "done" {
				var resp Response
				if err := json.Unmarshal([]byte(data), &resp); err != nil {
					return nil, fmt.Errorf("parsing done event: %w", err)
				}
				resp.RequestID = requestID
				return &resp, nil
			}

			if callback != nil {
				callback(event)
			}

			eventType = "" // reset for next event
			continue
		}

		// Empty line is the event separator in SSE.
	}

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading SSE stream: %w", err)
	}

	return nil, fmt.Errorf("SSE stream ended without done event")
}
