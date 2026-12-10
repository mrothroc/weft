package storageclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/apperrors"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/plugin"
)

// RouterSeam routes storage protocol requests.
type RouterSeam interface {
	RouteStorage(ctx context.Context, req *plugin.Request) (*plugin.Response, error)
}

// Client sends neutral storage component requests through the plugin router.
type Client struct {
	router RouterSeam
}

// New creates a storage protocol client backed by router.
func New(router RouterSeam) *Client {
	return &Client{router: router}
}

// MapProtocolError maps plugin protocol errors to neutral application
// sentinels. It switches ONLY on the semantic protocol error codes
// (transport.ProtocolCode*). Transport-specific artifacts such as raw HTTP
// status strings ("HTTP_404") are never handled here: this client faces the
// in-process storage handler, which emits semantic codes, and any real HTTP
// transport placed in front already normalizes its status into a semantic
// code before this mapper sees it. Keeping HTTP_* out of the domain-layer
// mapper is what stops wire detail from bleeding past the transport boundary.
func MapProtocolError(pe *plugin.ProtocolError) error {
	switch pe.Code {
	case transport.ProtocolCodeNotFound:
		return fmt.Errorf("%s: %w", pe.Message, apperrors.ErrNotFound)
	case transport.ProtocolCodeConflict:
		return fmt.Errorf("%s: %w", pe.Message, apperrors.ErrConflict)
	case transport.ProtocolCodeInvalid:
		return fmt.Errorf("%s: %w", pe.Message, apperrors.ErrInvalid)
	case transport.ProtocolCodeUnauthorized:
		return fmt.Errorf("%s: %w", pe.Message, apperrors.ErrUnauthorized)
	case transport.ProtocolCodeForbidden:
		return fmt.Errorf("%s: %w", pe.Message, apperrors.ErrForbidden)
	default:
		return pe
	}
}

// Route builds and routes a storage protocol request without sentinel mapping.
func (c *Client) Route(ctx context.Context, method string, payload any) (json.RawMessage, *plugin.ProtocolError, error) {
	params, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, fmt.Errorf("marshaling storage request: %w", err)
	}

	req := &plugin.Request{
		Type:      plugin.TypeRequest,
		Component: "storage",
		Method:    method,
		Params:    params,
		RequestID: uuid.NewString(),
	}

	resp, err := c.router.RouteStorage(ctx, req)
	if err != nil {
		var pe *plugin.ProtocolError
		if errors.As(err, &pe) {
			return nil, pe, nil
		}
		return nil, nil, err
	}

	if resp.Error != nil {
		return nil, resp.Error, nil
	}

	return resp.Result, nil, nil
}

// Send builds and routes a storage protocol request, mapping protocol errors
// to neutral application sentinels.
func (c *Client) Send(ctx context.Context, method string, payload any) (json.RawMessage, error) {
	result, pe, err := c.Route(ctx, method, payload)
	if err != nil {
		return nil, err
	}
	if pe != nil {
		return nil, MapProtocolError(pe)
	}
	return result, nil
}

// SendAndDecode sends a request and decodes the result into dest.
func (c *Client) SendAndDecode(ctx context.Context, method string, payload any, dest any) error {
	result, err := c.Send(ctx, method, payload)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(result, dest); err != nil {
		return fmt.Errorf("decoding storage response: %w", err)
	}
	return nil
}

// DecodeList decodes a storage list result into dest.
func (c *Client) DecodeList(result json.RawMessage, dest any) error {
	var envelope struct {
		Items json.RawMessage `json:"items"`
		Data  json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(result, &envelope); err == nil {
		listData := envelope.Items
		if len(listData) == 0 {
			listData = envelope.Data
		}
		if len(listData) > 0 {
			if err := json.Unmarshal(listData, dest); err != nil {
				return fmt.Errorf("decoding storage list data: %w", err)
			}
			return nil
		}
	}

	if err := json.Unmarshal(result, dest); err != nil {
		return fmt.Errorf("decoding storage list response: %w", err)
	}
	return nil
}

// SendListAndDecode sends a list request and decodes the result into dest.
func (c *Client) SendListAndDecode(ctx context.Context, method string, payload any, dest any) error {
	result, err := c.Send(ctx, method, payload)
	if err != nil {
		return err
	}
	return c.DecodeList(result, dest)
}
