package utils

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"time"
)

// NewRequestID 生成 32 位十六进制随机链路 ID。
func NewRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// KeysetCursor 表示基于 (created_at, id) 的游标分页载荷。
type KeysetCursor struct {
	CreatedAt time.Time `json:"c"`
	ID        int64     `json:"i"`
}

// EncodeCursor 将 (created_at, id) 编码为 URL 安全的 base64 字符串。
func EncodeCursor(createdAt time.Time, id int64) (string, error) {
	raw, err := json.Marshal(KeysetCursor{CreatedAt: createdAt.UTC(), ID: id})
	if err != nil {
		return "", fmt.Errorf("encode cursor: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// DecodeCursor 解析游标字符串为 KeysetCursor。
func DecodeCursor(token string) (KeysetCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return KeysetCursor{}, fmt.Errorf("decode cursor base64: %w", err)
	}
	var cur KeysetCursor
	if err := json.Unmarshal(raw, &cur); err != nil {
		return KeysetCursor{}, fmt.Errorf("decode cursor json: %w", err)
	}
	if cur.ID <= 0 || cur.CreatedAt.IsZero() {
		return KeysetCursor{}, fmt.Errorf("invalid cursor payload")
	}
	return cur, nil
}
