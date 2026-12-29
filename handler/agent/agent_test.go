package agent

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/richard667/forgeflow/consts/errcode"
)

func TestValidateAgentPayloadSafety_PlaintextAndLegacyFields(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "clean payload", raw: `{"name":"Coder","cli_type":"claude","extra_args":["--model","sonnet"]}`, wantErr: false},
		{name: "top level api_key", raw: `{"name":"Coder","api_key":"sk-123"}`, wantErr: true},
		{name: "uppercase API_KEY", raw: `{"name":"Coder","API_KEY":"sk-123"}`, wantErr: true},
		{name: "nested apikey in map", raw: `{"name":"Coder","meta":{"apiKey":"sk-123"}}`, wantErr: true},
		{name: "nested api-key in slice", raw: `{"name":"Coder","items":[{"Api-Key":"sk-123"}]}`, wantErr: true},
		{name: "legacy binding_mode rejected", raw: `{"name":"Coder","binding_mode":"pinned","cli_type":"claude"}`, wantErr: true},
		{name: "legacy worker_id rejected", raw: `{"name":"Coder","worker_id":1,"cli_type":"claude"}`, wantErr: true},
		{name: "legacy node_labels rejected", raw: `{"name":"Coder","node_labels":["mac"],"cli_type":"claude"}`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAgentPayloadSafety([]byte(tc.raw))
			if tc.wantErr && err == nil {
				t.Fatalf("validateAgentPayloadSafety(%s) expected error, got nil", tc.raw)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validateAgentPayloadSafety(%s) unexpected error: %v", tc.raw, err)
			}
		})
	}
}

func TestReadBoundedBody_F17_RejectsOversizedBodyWith413(t *testing.T) {
	okPayload := strings.Repeat("a", 1024)
	got, err := readBoundedBody(bytes.NewBufferString(okPayload))
	if err != nil || len(got) != 1024 {
		t.Fatalf("expected valid payload read, got len=%d err=%v", len(got), err)
	}

	oversized := bytes.Repeat([]byte("x"), maxAgentBodyBytes+10)
	_, err = readBoundedBody(bytes.NewReader(oversized))
	if err == nil {
		t.Fatalf("[F17] expected body exceeding %d bytes to be rejected", maxAgentBodyBytes)
	}
	var bizErr *errcode.Error
	if !errors.As(err, &bizErr) || bizErr.Code != errcode.CodePayloadTooLarge {
		t.Fatalf("[Spec004 E3] expected 413 PayloadTooLarge, got %v", err)
	}
}
