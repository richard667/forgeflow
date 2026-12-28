package utils

import "testing"

func TestEncryptDecryptAndMaskSecret(t *testing.T) {
	const master = "test-master-key-123"
	const secret = "sk-live-secret-9876543210"

	enc, err := EncryptSecret(master, secret)
	if err != nil {
		t.Fatalf("EncryptSecret failed: %v", err)
	}
	if enc == "" || enc == secret {
		t.Fatalf("expected opaque ciphertext, got %q", enc)
	}

	dec, err := DecryptSecret(master, enc)
	if err != nil {
		t.Fatalf("DecryptSecret failed: %v", err)
	}
	if dec != secret {
		t.Fatalf("got %q, want %q", dec, secret)
	}

	if _, err := DecryptSecret("wrong-master", enc); err == nil {
		t.Fatalf("expected error decrypting with wrong key")
	}

	masked := MaskSecret(secret)
	if masked != "sk-****3210" {
		t.Fatalf("unexpected mask %q", masked)
	}
}
