package storage

import (
	"errors"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func TestValidateBeginWorkSession(t *testing.T) {
	tests := []struct {
		name    string
		params  model.BeginWorkSession
		wantErr string
	}{
		{
			name: "empty agent id",
			params: model.BeginWorkSession{
				TaskID: "task-1",
			},
			wantErr: "BeginWorkSession: agent_id is required: invalid",
		},
		{
			name: "whitespace agent id",
			params: model.BeginWorkSession{
				AgentID: " \t\n",
				TaskID:  "task-1",
			},
			wantErr: "BeginWorkSession: agent_id is required: invalid",
		},
		{
			name: "empty task and release",
			params: model.BeginWorkSession{
				AgentID: "agent-1",
			},
			wantErr: "BeginWorkSession: at least one of task_id or release_id is required: invalid",
		},
		{
			name: "whitespace task and release",
			params: model.BeginWorkSession{
				AgentID:   "agent-1",
				TaskID:    " \t",
				ReleaseID: "\n",
			},
			wantErr: "BeginWorkSession: at least one of task_id or release_id is required: invalid",
		},
		{
			name: "task only",
			params: model.BeginWorkSession{
				AgentID: "agent-1",
				TaskID:  "task-1",
			},
		},
		{
			name: "release only",
			params: model.BeginWorkSession{
				AgentID:   "agent-1",
				ReleaseID: "release-1",
			},
		},
		{
			name: "task and release",
			params: model.BeginWorkSession{
				AgentID:   "agent-1",
				TaskID:    "task-1",
				ReleaseID: "release-1",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateBeginWorkSession(tt.params)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateBeginWorkSession() error = %v; want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateBeginWorkSession() error = nil; want %q", tt.wantErr)
			}
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("ValidateBeginWorkSession() error = %v; want model.ErrInvalid", err)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("ValidateBeginWorkSession() error = %q; want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestValidateEndWorkSession(t *testing.T) {
	tests := []struct {
		name    string
		params  model.EndWorkSession
		wantErr string
	}{
		{
			name: "ended",
			params: model.EndWorkSession{
				Status: model.WorkSessionStatusEnded,
			},
		},
		{
			name: "abandoned",
			params: model.EndWorkSession{
				Status: model.WorkSessionStatusAbandoned,
			},
		},
		{name: "revoked", params: model.EndWorkSession{Status: model.WorkSessionStatusRevoked}},
		{name: "cancelled", params: model.EndWorkSession{Status: model.WorkSessionStatusCancelled}},
		{
			name: "active",
			params: model.EndWorkSession{
				Status: model.WorkSessionStatusActive,
			},
			wantErr: "EndWorkSession: status must be 'ended', 'abandoned', 'revoked' or 'cancelled' (got \"active\"): invalid",
		},
		{
			name:    "empty",
			params:  model.EndWorkSession{},
			wantErr: "EndWorkSession: status must be 'ended', 'abandoned', 'revoked' or 'cancelled' (got \"\"): invalid",
		},
		{
			name: "garbage",
			params: model.EndWorkSession{
				Status: "garbage",
			},
			wantErr: "EndWorkSession: status must be 'ended', 'abandoned', 'revoked' or 'cancelled' (got \"garbage\"): invalid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateEndWorkSession(tt.params)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateEndWorkSession() error = %v; want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateEndWorkSession() error = nil; want %q", tt.wantErr)
			}
			if !errors.Is(err, model.ErrInvalid) {
				t.Fatalf("ValidateEndWorkSession() error = %v; want model.ErrInvalid", err)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("ValidateEndWorkSession() error = %q; want %q", err.Error(), tt.wantErr)
			}
		})
	}
}
