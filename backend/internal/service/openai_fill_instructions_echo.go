package service

// 补点后的回显还原（gptniubi 二开，见 openai_fill_instructions.go）。
//
// 补点把空 instructions 改成 "." 发给上游，上游会在响应里回显它，下游于是看到
// "."。这里在补点时记下补点前的值（与客户端原值等价的 JSON 值）和补点账号，
// 响应改写器（openai_response_model_rewrite.go）只对同一账号的响应把回显的
// instructions 换回该值。换号到不补点的账号（例如透传）时账号 ID 不符，不还原。

import (
	"bytes"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const openAIFillInstructionsEchoKey = "gptniubi.openai_fill_instructions_original"

// openAIFillInstructionsEchoMaxBytes 是要还原的原值上限。上游可能在每个流事件里
// 回显 instructions，还原会按事件数复制原值；超长的纯空白原值不还原（下游看到
// "."），避免放大内存和撑爆流式首包缓冲。正常客户端不会发这么长的空白。
const openAIFillInstructionsEchoMaxBytes = 1024

// openAIFillInstructionsEchoPaths 是响应里可能回显 instructions 的位置：流式事件的
// response.instructions；非流式体（含 SSE 转非流式取出的终态，可能不带 object）的
// 顶层 instructions；非流式出口接受的 data / data.response 包装。
var openAIFillInstructionsEchoPaths = []string{
	"response.instructions",
	"instructions",
	"data.instructions",
	"data.response.instructions",
}

type openAIFilledInstructionsRecord struct {
	accountID int64
	raw       []byte
}

// clearOpenAIFilledInstructions 清除本请求上一次构造上游请求时留下的记录。
func clearOpenAIFilledInstructions(c *gin.Context) {
	if c == nil {
		return
	}
	if _, ok := c.Get(openAIFillInstructionsEchoKey); ok {
		c.Set(openAIFillInstructionsEchoKey, nil)
	}
}

// markOpenAIFilledInstructions 记下补点前的 instructions：缺失或 null 记为 null，
// 其余（"" 或纯空白串）记其 JSON 文本；超过上限时不记（不还原）。字符串字面量不含裸换行，写回 SSE data 行不拆帧。
func markOpenAIFilledInstructions(c *gin.Context, accountID int64, original gjson.Result) {
	if c == nil {
		return
	}
	raw := []byte("null")
	if original.Exists() && original.Type != gjson.Null && original.Raw != "" {
		if len(original.Raw) > openAIFillInstructionsEchoMaxBytes {
			return
		}
		raw = append([]byte(nil), original.Raw...)
	}
	c.Set(openAIFillInstructionsEchoKey, &openAIFilledInstructionsRecord{accountID: accountID, raw: raw})
}

// openAIFilledInstructionsOriginal 返回要还原的值；本请求没有补点记录，或记录
// 不属于 account 时返回 nil。
func openAIFilledInstructionsOriginal(c *gin.Context, account *Account) []byte {
	if c == nil || account == nil {
		return nil
	}
	value, ok := c.Get(openAIFillInstructionsEchoKey)
	if !ok {
		return nil
	}
	record, _ := value.(*openAIFilledInstructionsRecord)
	if record == nil || record.accountID != account.ID || len(record.raw) == 0 {
		return nil
	}
	return record.raw
}

// containsInstructionsHint 是热路径上的字符串预检。
func containsInstructionsHint[T string | []byte](data T) bool {
	return strings.Contains(string(data), `"instructions"`)
}

// restoreOpenAIFilledInstructions 把 data 里已存在的回显 instructions 换成 original。
// 载荷不是合法 JSON、字段不存在或已等于原值时不动，返回入参。
func restoreOpenAIFilledInstructions(data, original []byte) []byte {
	if len(original) == 0 || !containsInstructionsHint(data) || !gjson.ValidBytes(data) {
		return data
	}
	updated := data
	for _, path := range openAIFillInstructionsEchoPaths {
		value := gjson.GetBytes(updated, path)
		if !value.Exists() || bytes.Equal([]byte(value.Raw), original) {
			continue
		}
		if next, err := sjson.SetRawBytes(updated, path, original); err == nil {
			updated = next
		}
	}
	return updated
}
