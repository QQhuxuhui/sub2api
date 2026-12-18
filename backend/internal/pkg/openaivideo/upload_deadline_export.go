package openaivideo

import (
	"errors"
	"io"
	"net/http"
	"time"
)

// gptniubi 二开：文件透传（service/openai_file_passthrough_upload.go）复用本站上传的整体读取截止时间。

// NewUploadDeadlineReader 给客户端上传体加整体读取截止时间：超时后通过 ResponseController
// 把连接读截止时间拨到过去，打断阻塞中的 Read。stop 必须在读取结束后调用。
func NewUploadDeadlineReader(w http.ResponseWriter, body io.ReadCloser, timeout time.Duration) (io.ReadCloser, func()) {
	return newUploadDeadlineReader(w, body, timeout)
}

// IsUploadTimeout 报告 err 是否为上传整体读取超时。
func IsUploadTimeout(err error) bool {
	return errors.Is(err, errUploadTimeout)
}
