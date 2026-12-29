package agent

import "testing"

func TestValidateFields_DecoupledAndExtraArgsDenylist(t *testing.T) {
	wid := int64(3)
	badWID := int64(0)

	cases := []struct {
		name           string
		agentName      string
		pinnedWorkerID *int64
		cliType        string
		permMode       string
		extraArgs      []string
		wantErr        bool
	}{
		{
			name:           "cross-worker reusable agent with nil pinned_worker_id",
			agentName:      "Go Coder",
			pinnedWorkerID: nil,
			cliType:        "claude",
			permMode:       "write_paths",
			extraArgs:      []string{"--model", "sonnet"},
			wantErr:        false,
		},
		{
			name:           "optionally pinned agent",
			agentName:      "Mac Codex",
			pinnedWorkerID: &wid,
			cliType:        "codex",
			permMode:       "readonly",
			wantErr:        false,
		},
		{
			name:           "non-positive pinned_worker_id rejected",
			agentName:      "Bad Pinned",
			pinnedWorkerID: &badWID,
			cliType:        "claude",
			wantErr:        true,
		},
		{
			name:      "unsupported custom cli_type rejected",
			agentName: "Custom CLI",
			cliType:   "my-custom-cli",
			wantErr:   true,
		},
		{
			name:      "forbidden extra_args rejected",
			agentName: "Unsafe Agent",
			cliType:   "claude",
			extraArgs: []string{"--dangerously-skip-permissions"},
			wantErr:   true,
		},
		{
			name:      "invalid permission_mode rejected",
			agentName: "Bad Perm",
			cliType:   "gemini",
			permMode:  "root_shell",
			wantErr:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := validateFields(tc.agentName, tc.pinnedWorkerID, tc.cliType, nil, tc.permMode, tc.extraArgs)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
