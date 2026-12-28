package utils

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// GenerateRandomKey 生成带前缀的全局随机唯一 key（仅含小写字母、数字和连字符，满足 2-64 字符契约）。
func GenerateRandomKey(prefix string) string {
	p := strings.TrimSpace(strings.ToLower(prefix))
	if p == "" {
		p = "item"
	}
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%s-%x", p, time.Now().UnixNano())
	}
	return fmt.Sprintf("%s-%s", p, hex.EncodeToString(buf[:]))
}
