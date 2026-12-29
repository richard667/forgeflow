package agent

import (
	"strings"
	"testing"
)

func TestValidateCLIAgentFields(t *testing.T) {
	wid := int64(7)
	cases := []struct {
		name           string
		agentName      string
		bindingMode    string
		workerID       *int64
		cliType        string
		permissionMode string
		wantErr        bool
	}{
		{
			name:           "valid pinned",
			agentName:      "Mac Claude",
			bindingMode:    "pinned",
			workerID:       &wid,
			cliType:        "claude",
			permissionMode: "write_paths",
		},
		{
			name:           "empty binding_mode defaults to pinned",
			agentName:      "Default Pinned Codex",
			bindingMode:    "",
			workerID:       &wid,
			cliType:        "codex",
			permissionMode: "readonly",
		},
		{
			name:           "pinned missing worker_id",
			agentName:      "Broken Pinned",
			bindingMode:    "pinned",
			workerID:       nil,
			cliType:        "claude",
			permissionMode: "write_paths",
			wantErr:        true,
		},
		{
			name:           "dynamic binding_mode rejected",
			agentName:      "Rejected Dynamic",
			bindingMode:    "dynamic",
			workerID:       nil,
			cliType:        "claude",
			permissionMode: "write_paths",
			wantErr:        true,
		},
		{
			name:           "invalid permission mode",
			agentName:      "Bad Perm",
			bindingMode:    "pinned",
			workerID:       &wid,
			cliType:        "claude",
			permissionMode: "god_mode",
			wantErr:        true,
		},
		{
			name:           "F17/R57 60 chinese chars allowed",
			agentName:      strings.Repeat("代", 60),
			bindingMode:    "pinned",
			workerID:       &wid,
			cliType:        "claude",
			permissionMode: "write_paths",
			wantErr:        false,
		},
		{
			name:           "F17/R57 128 chinese chars allowed",
			agentName:      strings.Repeat("代", 128),
			bindingMode:    "pinned",
			workerID:       &wid,
			cliType:        "claude",
			permissionMode: "write_paths",
			wantErr:        false,
		},
		{
			name:           "F17/R57 129 chinese chars rejected",
			agentName:      strings.Repeat("代", 129),
			bindingMode:    "pinned",
			workerID:       &wid,
			cliType:        "claude",
			permissionMode: "write_paths",
			wantErr:        true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateFields(tc.agentName, tc.bindingMode, tc.workerID, tc.cliType, nil, tc.permissionMode, nil)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
