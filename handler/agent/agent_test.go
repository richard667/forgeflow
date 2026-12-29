package agent

import (
	"bytes"
	"strings"
	"testing"
)

func TestHasPlaintextAPIKey_F17_RecursiveAndCaseInsensitive(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{name: "clean payload", raw: `{"name":"Coder","cli_type":"claude","extra_args":["--model","sonnet"]}`, want: false},
		{name: "top level api_key", raw: `{"name":"Coder","api_key":"sk-123"}`, want: true},
		{name: "uppercase API_KEY", raw: `{"name":"Coder","API_KEY":"sk-123"}`, want: true},
		{name: "nested apikey in map", raw: `{"name":"Coder","meta":{"apiKey":"sk-123"}}`, want: true},
		{name: "nested api-key in slice", raw: `{"name":"Coder","items":[{"Api-Key":"sk-123"}]}`, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasPlaintextAPIKey([]byte(tc.raw)); got != tc.want {
				t.Fatalf("hasPlaintextAPIKey(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestReadBoundedBody_F17_RejectsOversizedBody(t *testing.T) {
	okPayload := strings.Repeat("a", 1024)
	got, err := readBoundedBody(bytes.NewBufferString(okPayload))
	if err != nil || len(got) != 1024 {
		t.Fatalf("expected valid payload read, got len=%d err=%v", len(got), err)
	}

	oversized := bytes.Repeat([]byte("x"), maxAgentBodyBytes+10)
	if _, err := readBoundedBody(bytes.NewReader(oversized)); err == nil {
		t.Fatalf("[F17] expected body exceeding %d bytes to be rejected", maxAgentBodyBytes)
	}
}
