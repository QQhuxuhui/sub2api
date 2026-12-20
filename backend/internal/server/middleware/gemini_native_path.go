package middleware

import "strings"

// geminiInteractionsV1Path 是 /v1 下的 Gemini 原生 Interactions 别名（/v1beta 已由前缀覆盖）。
const geminiInteractionsV1Path = "/v1/interactions"

// IsGeminiInteractionsV1Path 判断路径是否为 /v1/interactions 本身或其子路径。
func IsGeminiInteractionsV1Path(path string) bool {
	return path == geminiInteractionsV1Path || strings.HasPrefix(path, geminiInteractionsV1Path+"/")
}

// IsGeminiNativePath 判断路径是否为 Gemini 原生入口：/v1beta、/antigravity/v1beta 前缀，
// 或 /v1/interactions 别名。错误格式、查询参数鉴权等按 Google 协议处理。
func IsGeminiNativePath(path string) bool {
	return strings.HasPrefix(path, "/v1beta") || strings.HasPrefix(path, "/antigravity/v1beta") || IsGeminiInteractionsV1Path(path)
}
