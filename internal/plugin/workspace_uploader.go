package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"wefthq.dev/weft/core/plugin/daemonproto"

	"github.com/google/uuid"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/dispatchoptions"
)

// Bounded host-side workspace-upload reasons. They are rendered verbatim and
// never carry provider text.
const (
	workspaceUploadReasonRouteRefused        = "route_refused"
	workspaceUploadReasonProviderUnavailable = "provider_unavailable"
	workspaceUploadReasonTransportFailed     = "transport_failed"
)

// Neutral workspace-upload codes the provider may emit. A plugin-origin error
// without validated evidence is trusted only for these three; any other code is
// unclassified.
const (
	workspaceUploadCodeTooLarge  = "workspace_too_large"
	workspaceUploadCodeTransient = "workspace_upload_transient"
	workspaceUploadCodeRefresh   = "workspace_upload_refresh"
)

// WorkspaceUploadError carries a bounded upload-failure classification: the
// provider's neutral code for retry classification, or a host reason when the
// host could not obtain a plugin code. It never carries the provider's
// diagnostic message.
type WorkspaceUploadError struct {
	Code string
}

func (*WorkspaceUploadError) Error() string {
	return "workspace-upload provider refused the upload"
}

// UploadReason exposes the bounded classification without provider diagnostics.
// It is the neutral seam the host retry/render layer consults.
func (e *WorkspaceUploadError) UploadReason() string { return e.Code }

// PluginWorkspaceUploader adapts the plugin's workspace component to stage the
// workspace as an execution artifact. The provider handles archive creation,
// destination, and transport — the host just sends the request.
type PluginWorkspaceUploader struct {
	router *ComponentRouter
}

// NewPluginWorkspaceUploader creates a workspace uploader backed by the plugin.
func NewPluginWorkspaceUploader(router *ComponentRouter) *PluginWorkspaceUploader {
	return &PluginWorkspaceUploader{router: router}
}

// Upload sends a workspace stage request to the plugin's workspace component
// and returns the neutral artifact reference the provider produced. Provider
// errors surface as *WorkspaceUploadError carrying the provider's neutral
// error code for the composition root to classify.
func (u *PluginWorkspaceUploader) Upload(ctx context.Context, taskID, projectRoot string) (*daemonproto.WorkspaceUploadResult, error) {
	params, err := json.Marshal(map[string]string{
		"task_id":        taskID,
		"workspace_path": projectRoot,
	})
	if err != nil {
		return nil, fmt.Errorf("marshal workspace upload request: %w", err)
	}

	req := &Request{
		Type:      TypeRequest,
		Component: "workspace",
		Method:    "upload",
		Params:    params,
		RequestID: uuid.NewString(),
	}

	resp, err := u.router.RouteWorkspace(ctx, req)
	if err != nil {
		return nil, workspaceUploadRouteFailure(err)
	}
	if resp == nil {
		return nil, dispatchoptions.Refusal(dispatchoptions.Shape)
	}
	if resp.Error != nil {
		return nil, &WorkspaceUploadError{Code: resp.Error.Code}
	}
	return decodeWorkspaceUploadResult(resp.Result)
}

func workspaceUploadRouteFailure(err error) error {
	if IsDaemonRestartRequired(err) {
		return err
	}
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	var coded interface{ ErrorCode() string }
	if errors.As(err, &coded) && coded.ErrorCode() == transport.ProtocolCodeFrameTooLarge {
		return &transport.ProtocolError{Code: transport.ProtocolCodeFrameTooLarge, Message: "workspace upload frame exceeds the transport limit"}
	}
	// A missing capability is a host routing fact, distinct from a transport
	// failure. Check it before the generic ProtocolError because it unwraps to
	// one.
	var missing *missingCapabilityError
	if errors.As(err, &missing) {
		return &WorkspaceUploadError{Code: workspaceUploadReasonProviderUnavailable}
	}
	var refused *bindingRefusedError
	if errors.As(err, &refused) {
		return &WorkspaceUploadError{Code: workspaceUploadReasonRouteRefused}
	}
	// Validated wire evidence is the full authority: the code is trusted. A
	// plugin-origin error without that evidence is trusted only for the three
	// known upload codes; anything else is unclassified. A host-synthesised
	// ProtocolError (TIMEOUT, crash, framing) is neither and is a transport
	// failure.
	var protocol *transport.ProtocolError
	if errors.As(err, &protocol) {
		if protocol.HasValidatedErrorEvidence() {
			return &WorkspaceUploadError{Code: protocol.Code}
		}
		if protocol.ReceivedFromPlugin() {
			switch protocol.Code {
			case workspaceUploadCodeTooLarge, workspaceUploadCodeTransient, workspaceUploadCodeRefresh:
				return &WorkspaceUploadError{Code: protocol.Code}
			}
			return &WorkspaceUploadError{}
		}
		return &WorkspaceUploadError{Code: workspaceUploadReasonTransportFailed}
	}
	return &WorkspaceUploadError{}
}

var workspaceUploadResultFields = []string{"object_path", "sha256", dispatchoptions.Field}

func decodeWorkspaceUploadResult(raw json.RawMessage) (*daemonproto.WorkspaceUploadResult, error) {
	fields, err := jsonstrict.Object(raw, workspaceUploadResultFields, jsonstrict.WithMaxBytes(transport.DefaultMaxFrameBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth))
	if err != nil {
		return nil, dispatchoptions.Refusal(dispatchoptions.Shape)
	}
	options, err := dispatchoptions.DecodeMember(fields[dispatchoptions.Field])
	if err != nil {
		return nil, err
	}
	result := &daemonproto.WorkspaceUploadResult{ProviderOptions: options}
	for key, destination := range map[string]*string{"object_path": &result.ArtifactURI, "sha256": &result.SHA256} {
		if field, present := fields[key]; present {
			if err := json.Unmarshal(field, destination); err != nil {
				return nil, dispatchoptions.Refusal(dispatchoptions.Shape)
			}
		}
	}
	return result, nil
}
