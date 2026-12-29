package user

import (
	"context"
	"strings"
	"testing"

	"github.com/richard667/forgeflow/consts/errcode"
)

func TestValidatePasswordBytes(t *testing.T) {
	if err := validatePasswordBytes("1234567"); err == nil {
		t.Fatalf("expected 7-byte password to fail")
	}
	if err := validatePasswordBytes("12345678"); err != nil {
		t.Fatalf("expected 8-byte password to pass, got %v", err)
	}
	if err := validatePasswordBytes(strings.Repeat("a", 72)); err != nil {
		t.Fatalf("expected 72-byte password to pass, got %v", err)
	}
	if err := validatePasswordBytes(strings.Repeat("a", 73)); err == nil {
		t.Fatalf("expected 73-byte password to fail (no bcrypt truncation)")
	}
	// 多字节 UTF-8 字符按字节计数，25 个中文字符 = 75 字节 > 72 字节
	if err := validatePasswordBytes(strings.Repeat("密", 25)); err == nil {
		t.Fatalf("expected 75-byte UTF-8 password to fail")
	}
}

func TestCreateValidationWithoutDB(t *testing.T) {
	svc := NewUserService()
	cases := []CreateInput{
		{Username: "a", DisplayName: "Too Short", Password: "password123", Role: "member"},
		{Username: "bad user", DisplayName: "Space", Password: "password123", Role: "member"},
		{Username: "valid_user", DisplayName: "   ", Password: "password123", Role: "member"},
		{Username: "valid_user", DisplayName: "OK", Password: "short", Role: "member"},
		{Username: "valid_user", DisplayName: "OK", Password: strings.Repeat("x", 73), Role: "member"},
		{Username: "valid_user", DisplayName: "OK", Password: "password123", Role: "owner"},
	}
	for _, tc := range cases {
		_, err := svc.Create(context.Background(), tc)
		biz := errcode.FromError(err)
		if biz == nil || biz.Code != errcode.CodeInvalidParam {
			t.Fatalf("expected 100400 for %+v, got %v", tc, err)
		}
	}
}

func TestDeleteSelfRejected(t *testing.T) {
	svc := NewUserService()
	err := svc.Delete(context.Background(), 7, 7)
	biz := errcode.FromError(err)
	if biz == nil || biz.Code != errcode.CodeConflict {
		t.Fatalf("expected 100409 when deleting self, got %v", err)
	}
}
