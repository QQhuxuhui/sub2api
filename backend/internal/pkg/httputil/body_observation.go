package httputil

import (
	"net/http"
	"strings"
)

// requestBodyHasContentEncoding 报告请求正文是否带需要解码的内容编码，判定与
// readRequestBodyWithBudget 读完后的分支一致。
func requestBodyHasContentEncoding(req *http.Request) bool {
	enc := strings.ToLower(strings.TrimSpace(req.Header.Get("Content-Encoding")))
	return enc != "" && enc != "identity"
}
