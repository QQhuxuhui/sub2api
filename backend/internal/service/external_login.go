package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
)

// ExternalLoginAudience 是外部系统登录票据的固定受众（tom-monitor 企业监控）。
const ExternalLoginAudience = "tom-monitor"

// ExternalLoginTicketVersion 是票据格式版本。
const ExternalLoginTicketVersion = 1

// ExternalLoginTicketTTLSeconds 是票据有效期（秒）。
const ExternalLoginTicketTTLSeconds = 60

// ExternalLoginTicket 是外部系统登录票据的载荷。
//
// 字段顺序与 JSON 标签必须与 tom-monitor internal/auth/sso.go 的 Ticket 完全一致：
// encoding/json 按字段声明顺序序列化，签名覆盖序列化结果，任何调整都会让两端校验失败。
type ExternalLoginTicket struct {
	V     int    `json:"v"`
	Aud   string `json:"aud"`
	UID   int64  `json:"uid"`
	Iat   int64  `json:"iat"`
	Exp   int64  `json:"exp"`
	Nonce string `json:"nonce"`
	FP    string `json:"fp"`
}

var externalLoginNoncePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// ValidExternalLoginNonce 报告 s 是否为合法的外部登录 nonce（43 字符 base64url，无填充）。
func ValidExternalLoginNonce(s string) bool {
	return externalLoginNoncePattern.MatchString(s)
}

// ExternalLoginFingerprint 计算账号指纹：hex(SHA-256(lower(trim(email)) + "\n" + passwordHash))。
// 邮箱或密码变化都会改变指纹，外部系统据此识别账号凭据已变更。
func ExternalLoginFingerprint(email, passwordHash string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email)) + "\n" + passwordHash))
	return hex.EncodeToString(sum[:])
}

// SignExternalLoginTicket 返回 b64url(json) + "." + b64url(HMAC-SHA256(secret, 第一段))。
func SignExternalLoginTicket(secret []byte, t ExternalLoginTicket) string {
	payload, err := json.Marshal(t)
	if err != nil {
		// 结构体只含基本类型，Marshal 不会失败。
		panic("external login ticket marshal: " + err.Error())
	}
	head := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(head))
	return head + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
