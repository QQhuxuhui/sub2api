//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// 合并上游 v0.2.30 的 content_moderation：取上游的 enqueue 结构（含懒创建队列），
// enqueueAsync / enqueueRecord 开头补 input.Body = nil，排队任务不保留请求体原文。
// 预建队列的情形已由 TestContentModerationQueueDoesNotRetainRequestBody 覆盖，这里补懒创建队列。
func TestContentModerationLazyQueueDropsRequestBody(t *testing.T) {
	body := []byte(`{"model":"m","input":"secret prompt"}`)
	input := ContentModerationCheckInput{Body: body, Model: "m", Endpoint: "/v1/responses", UserID: 7}

	s := &ContentModerationService{asyncQueueLazy: true}
	require.False(t, s.queueDisabled())
	s.enqueueAsync(input, nil, ContentModerationInput{Text: "extracted"}, "hash-a")
	s.enqueueRecord(input, nil, &ContentModerationLog{Action: "allow"}, "hash-r", true, false)

	s.asyncQueueMu.RLock()
	queue := s.asyncQueue
	s.asyncQueueMu.RUnlock()
	require.NotNil(t, queue, "the lazy queue is created on first enqueue")
	require.Len(t, queue, 2)

	asyncTask := <-queue
	require.Nil(t, asyncTask.input.Body)
	require.Nil(t, asyncTask.log, "first task is the enqueueAsync one")
	require.Equal(t, "extracted", asyncTask.content.Text)
	require.Equal(t, "hash-a", asyncTask.inputHash)
	require.Equal(t, "m", asyncTask.input.Model)

	recordTask := <-queue
	require.Nil(t, recordTask.input.Body)
	require.NotNil(t, recordTask.log)
	require.Equal(t, "hash-r", recordTask.inputHash)
	require.Equal(t, int64(7), recordTask.input.UserID)

	require.Equal(t, `{"model":"m","input":"secret prompt"}`, string(input.Body), "the caller's value is untouched")
}
