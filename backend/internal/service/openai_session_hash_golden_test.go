//go:build unit

package service

// 会话哈希金样回归（合并上游 v0.2.30，spec「设计 3」第 6 条 / T3）。
//
// 合并时 OpenAI 会话哈希换成了上游的单遍零拷贝实现（deriveOpenAIBodySessionHashes
// 等），并删除了 gptniubi 的 session seed memo。粘性会话键（currentHash/legacyHash）
// 与出口缓存模拟键（openAICacheExitSimSessionKey，内部用
// deriveOpenAIAnchoredContentSessionSeed）一旦变化，升级时所有粘性绑定与模拟缓存
// 都会整体重置，因此这里要求合并后的结果与合并前逐字节一致。
//
// 金样来源：合并前二开提交 d29a2c65d（gptniubi 分支）。生成方法：
//   git worktree add --detach <dir> d29a2c65d
//   把本文件复制进该 worktree 的 backend/internal/service/，追加一个只打印
//   computeOpenAISessionHashGolden 结果的临时测试并运行（合并前生产路径会先
//   EnableOpenAISessionSeedMemo，生成时已核对开/关 memo 两种结果一致），
//   把输出粘贴为下方 openAISessionHashGoldenExpected。
// 种子本身可能很长（含内联图片），金样里记录其 sha256 与字节长度，等价于逐字节比较。

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

type openAISessionHashGoldenCase struct {
	name    string
	path    string
	body    string
	headers map[string]string
	grok    bool
}

type openAISessionHashGoldenResult struct {
	currentHash     string
	legacyHash      string
	contentSeedSHA  string
	contentSeedLen  int
	anchoredSeedSHA string
	anchoredSeedLen int
	exitSimKey      string
}

const openAISessionHashGoldenAPIKeyID int64 = 4242

func openAISessionHashGoldenSHA(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func openAISessionHashGoldenImage() string {
	// 确定性的伪 base64 内联图片（约 48KB），覆盖大内联图片的流式路径。
	var b strings.Builder
	alphabet := "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	for i := 0; i < 48*1024; i++ {
		b.WriteByte(alphabet[(i*31+7)%len(alphabet)])
	}
	return "data:image/png;base64," + b.String()
}

func openAISessionHashGoldenLongChat() string {
	var b strings.Builder
	b.WriteString(`{"model":"gpt-6.1","stream":true,"messages":[{"role":"system","content":"You are a careful assistant."}`)
	for i := 0; i < 40; i++ {
		b.WriteString(`,{"role":"user","content":"turn ` + strconv.Itoa(i) + ` question: explain step ` + strconv.Itoa(i) + `"}`)
		b.WriteString(`,{"role":"assistant","content":"answer ` + strconv.Itoa(i) + `"}`)
	}
	b.WriteString(`,{"role":"user","content":"final question"}]}`)
	return b.String()
}

func openAISessionHashGoldenLongResponses() string {
	var b strings.Builder
	b.WriteString(`{"model":"gpt-6.1-codex","instructions":"You are Codex, a coding agent.","stream":true,"store":false,"input":[`)
	b.WriteString(`{"type":"message","role":"developer","content":[{"type":"input_text","text":"<permissions>sandbox</permissions>"}]}`)
	b.WriteString(`,{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>cwd=/repo</environment_context>"}]}`)
	b.WriteString(`,{"type":"message","role":"user","content":[{"type":"input_text","text":"fix the failing test"}]}`)
	for i := 0; i < 25; i++ {
		id := strconv.Itoa(i)
		b.WriteString(`,{"type":"reasoning","summary":[],"encrypted_content":"gAAAA` + id + `"}`)
		b.WriteString(`,{"type":"function_call","name":"shell","arguments":"{\"cmd\":[\"ls\",\"-la\"]}","call_id":"call_` + id + `"}`)
		b.WriteString(`,{"type":"function_call_output","call_id":"call_` + id + `","output":"total ` + id + `\n"}`)
	}
	b.WriteString(`],"tools":[{"type":"function","name":"shell","description":"run","parameters":{"type":"object","properties":{"cmd":{"type":"array","items":{"type":"string"}}},"required":["cmd"]}}]}`)
	return b.String()
}

func openAISessionHashGoldenCases() []openAISessionHashGoldenCase {
	img := openAISessionHashGoldenImage()
	return []openAISessionHashGoldenCase{
		{name: "codex_responses_prompt_cache_key", path: "/v1/responses",
			body: `{"model":"gpt-6.1-codex","prompt_cache_key":"019b-codex-session-abc","instructions":"You are Codex.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}],"stream":true}`},
		{name: "codex_responses_no_key", path: "/v1/responses",
			body: `{"model":"gpt-6.1-codex","instructions":"You are Codex.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello"}]}],"stream":true}`},
		{name: "codex_responses_prompt_cache_key_whitespace", path: "/v1/responses",
			body: `{"model":"gpt-6.1-codex","prompt_cache_key":"  spaced-key  ","input":"hi"}`},
		{name: "codex_responses_long_multiturn", path: "/v1/responses", body: openAISessionHashGoldenLongResponses()},
		{name: "responses_previous_response_id", path: "/v1/responses",
			body: `{"model":"gpt-6.1","previous_response_id":"resp_0123456789abcdef","input":[{"role":"user","content":"continue"}]}`},
		{name: "responses_input_string", path: "/v1/responses",
			body: `{"model":"gpt-6.1","instructions":"Be terse.","input":"what is 2+2?"}`},
		{name: "responses_input_image", path: "/v1/responses",
			body: `{"model":"gpt-6.1","input":[{"role":"user","content":[{"type":"input_text","text":"describe"},{"type":"input_image","image_url":"` + img + `"}]}]}`},
		{name: "responses_image_only_user", path: "/v1/responses",
			body: `{"model":"gpt-6.1","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + img + `"}]}]}`},
		{name: "responses_ws_envelope_prompt_cache_key", path: "/v1/responses",
			body: `{"type":"response.create","response":{"model":"gpt-6.1-codex","prompt_cache_key":"ws-env-key","input":"hi"}}`},
		{name: "responses_ws_envelope_no_key", path: "/v1/responses",
			body: `{"type":"response.create","response":{"model":"gpt-6.1-codex","input":"hi"}}`},
		{name: "responses_leading_whitespace_key", path: "/v1/responses",
			body: "  \n" + `{"model":"gpt-6.1","prompt_cache_key":"lead-ws-key","input":"hi"}`},
		{name: "chat_completions_system_user", path: "/v1/chat/completions",
			body: `{"model":"gpt-6.1","messages":[{"role":"system","content":"You are helpful."},{"role":"user","content":"Hi there"}]}`},
		{name: "chat_completions_developer_system_multi", path: "/v1/chat/completions",
			body: `{"model":"gpt-6.1","messages":[{"role":"developer","content":"dev rules"},{"role":"system","content":[{"type":"text","text":"sys part 1"},{"type":"text","text":"sys part 2"}]},{"role":"user","content":[{"type":"text","text":"question"}]},{"role":"assistant","content":"a"},{"role":"user","content":"follow"}]}`},
		{name: "chat_completions_image_url", path: "/v1/chat/completions",
			body: `{"model":"gpt-6.1","messages":[{"role":"user","content":[{"type":"text","text":"what is this"},{"type":"image_url","image_url":{"url":"` + img + `","detail":"high"}}]}]}`},
		{name: "chat_completions_long_multiturn", path: "/v1/chat/completions", body: openAISessionHashGoldenLongChat()},
		{name: "chat_completions_tools_functions", path: "/v1/chat/completions",
			body: `{"model":"gpt-6.1","tools":[{"type":"function","function":{"name":"get_weather","parameters":{"type":"object","properties":{"city":{"type":"string"},"days":{"type":"integer","minimum":1.0,"maximum":1e1}},"required":["city"]}}}],"functions":[{"name":"legacy_fn","parameters":{}}],"messages":[{"role":"user","content":"weather?"}]}`},
		{name: "chat_completions_json_escapes", path: "/v1/chat/completions",
			body: `{"model":"gpt-6.1","messages":[{"role":"system","content":"quote \" slash \/ back \\ tab \t nl \n uni \u4e2d\u6587 emoji \ud83d\ude00 <tag>&amp;"},{"role":"user","content":"line1\nline2\r\n\u0041\u00e9   "}]}`},
		{name: "chat_completions_trailing_space_and_unicode", path: "/v1/chat/completions",
			body: `{"model":" GPT-6.1 ","messages":[{"role":"user","content":"  中文问题，带全角空格　  "}]}`},
		{name: "chat_completions_model_only", path: "/v1/chat/completions",
			body: `{"model":"gpt-6.1","messages":[]}`},
		{name: "chat_completions_assistant_first", path: "/v1/chat/completions",
			body: `{"model":"gpt-6.1","messages":[{"role":"assistant","content":"prefill"},{"role":"user","content":"after"}]}`},
		{name: "chat_completions_key_order_spaces", path: "/v1/chat/completions",
			body: `{ "messages" : [ { "content" : "Hi there" , "role" : "user" } ] , "model" : "gpt-6.1" }`},
		{name: "header_session_id", path: "/v1/responses",
			headers: map[string]string{"session_id": "hdr-session-1"},
			body:    `{"model":"gpt-6.1-codex","prompt_cache_key":"ignored-by-header","input":"hi"}`},
		{name: "header_conversation_id", path: "/v1/chat/completions",
			headers: map[string]string{"conversation_id": "conv-xyz"},
			body:    `{"model":"gpt-6.1","messages":[{"role":"user","content":"hi"}]}`},
		{name: "header_x_session_affinity", path: "/v1/chat/completions",
			headers: map[string]string{"x-session-affinity": "oc-aff-1"},
			body:    `{"model":"gpt-6.1","messages":[{"role":"user","content":"hi"}]}`},
		{name: "grok_content_fallback", path: "/v1/responses", grok: true,
			body: `{"model":"Grok-5","instructions":"be witty","input":[{"role":"user","content":"tell a joke"}]}`},
		{name: "grok_chat_content_fallback", path: "/v1/chat/completions", grok: true,
			body: `{"model":"grok-5-fast","messages":[{"role":"system","content":"sys"},{"role":"user","content":"hi"}]}`},
		{name: "grok_prompt_cache_key", path: "/v1/responses", grok: true,
			body: `{"model":"grok-5","prompt_cache_key":"grok-key-1","input":"hi"}`},
		{name: "grok_previous_response_id", path: "/v1/responses", grok: true,
			body: `{"model":"grok-5","previous_response_id":"resp_abcdef0123456789","input":"continue"}`},
		{name: "grok_previous_response_id_message_kind", path: "/v1/responses", grok: true,
			body: `{"model":"grok-5","previous_response_id":"msg_abcdef0123456789","input":"continue"}`},
		{name: "grok_header_conv_id", path: "/v1/responses", grok: true,
			headers: map[string]string{"x-grok-conv-id": "grok-conv-77"},
			body:    `{"model":"grok-5","input":"hi"}`},
		{name: "grok_no_model", path: "/v1/responses", grok: true,
			body: `{"input":"hi without model"}`},
		{name: "non_grok_with_grok_header", path: "/v1/responses",
			headers: map[string]string{"x-grok-conv-id": "should-be-ignored"},
			body:    `{"model":"gpt-6.1","input":"hi"}`},
		{name: "invalid_json", path: "/v1/responses", body: `{"model":"gpt-6.1","input":`},
		{name: "empty_body", path: "/v1/responses", body: ``},
	}
}

func computeOpenAISessionHashGolden(t *testing.T, tc openAISessionHashGoldenCase) openAISessionHashGoldenResult {
	t.Helper()
	gin.SetMode(gin.TestMode)
	newCtx := func() *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", tc.path, nil)
		for k, v := range tc.headers {
			c.Request.Header.Set(k, v)
		}
		if tc.grok {
			c.Set("api_key", &APIKey{ID: openAISessionHashGoldenAPIKeyID, Group: &Group{Platform: PlatformGrok}})
		}
		return c
	}
	body := []byte(tc.body)
	svc := &OpenAIGatewayService{}

	c := newCtx()
	current := svc.GenerateSessionHash(c, body)
	legacy := openAILegacySessionHashFromContext(c.Request.Context())

	content := deriveOpenAIContentSessionSeed(body)
	anchored := deriveOpenAIAnchoredContentSessionSeed(body)
	exitKey := openAICacheExitSimSessionKey(newCtx(), openAISessionHashGoldenAPIKeyID, body)

	return openAISessionHashGoldenResult{
		currentHash:     current,
		legacyHash:      legacy,
		contentSeedSHA:  openAISessionHashGoldenSHA(content),
		contentSeedLen:  len(content),
		anchoredSeedSHA: openAISessionHashGoldenSHA(anchored),
		anchoredSeedLen: len(anchored),
		exitSimKey:      exitKey,
	}
}

// 由 d29a2c65d 生成，勿手改；新旧实现不一致时应修实现而不是改金样。
var openAISessionHashGoldenExpected = map[string]openAISessionHashGoldenResult{
	"codex_responses_prompt_cache_key": {
		currentHash:     "a665b94df4a0737d",
		legacyHash:      "8b79a43cb0641b93f43e07f262c88e9f1c34be8e6c64ad3b6dc35e28fb427bcc",
		contentSeedSHA:  "ca0bbf9a03c6312950aab959eab011ac7d95b5de928fa5d5e5ef2ce1cd7a2b1f",
		contentSeedLen:  107,
		anchoredSeedSHA: "ca0bbf9a03c6312950aab959eab011ac7d95b5de928fa5d5e5ef2ce1cd7a2b1f",
		anchoredSeedLen: 107,
		exitSimKey:      "baae06e27e4a1d7eca1d091b1ab2cdad",
	},
	"codex_responses_no_key": {
		currentHash:     "eb62dec563179998",
		legacyHash:      "ca0bbf9a03c6312950aab959eab011ac7d95b5de928fa5d5e5ef2ce1cd7a2b1f",
		contentSeedSHA:  "ca0bbf9a03c6312950aab959eab011ac7d95b5de928fa5d5e5ef2ce1cd7a2b1f",
		contentSeedLen:  107,
		anchoredSeedSHA: "ca0bbf9a03c6312950aab959eab011ac7d95b5de928fa5d5e5ef2ce1cd7a2b1f",
		anchoredSeedLen: 107,
		exitSimKey:      "8e7b148c659528deda0b578ef1f56dc5",
	},
	"codex_responses_prompt_cache_key_whitespace": {
		currentHash:     "6ade350655d21ae6",
		legacyHash:      "30a5b4496b2074495fc702237e6b7099374c97dccebcb8201208a3f968d357ec",
		contentSeedSHA:  "5d3c1cab8f48c5a58083db54b4e5e3fd326b6cd02ae27f81e53a941db7d1073f",
		contentSeedLen:  38,
		anchoredSeedSHA: "5d3c1cab8f48c5a58083db54b4e5e3fd326b6cd02ae27f81e53a941db7d1073f",
		anchoredSeedLen: 38,
		exitSimKey:      "9efac54eeb821249263fd89071fee965",
	},
	"codex_responses_long_multiturn": {
		currentHash:     "8b03b7dc530af7b8",
		legacyHash:      "383c37146c3e95a4551a6e3819a80e9d4b189a4f363f610600f679a956f2debf",
		contentSeedSHA:  "383c37146c3e95a4551a6e3819a80e9d4b189a4f363f610600f679a956f2debf",
		contentSeedLen:  462,
		anchoredSeedSHA: "383c37146c3e95a4551a6e3819a80e9d4b189a4f363f610600f679a956f2debf",
		anchoredSeedLen: 462,
		exitSimKey:      "0f6b5aa938e116a2ef6f03feb87507e3",
	},
	"responses_previous_response_id": {
		currentHash:     "53a9fe1ad7a561e0",
		legacyHash:      "4c754bd0fbc75eadfec2fbb482d61eb0b87cd23db71072d39d6fe09667014227",
		contentSeedSHA:  "4c754bd0fbc75eadfec2fbb482d61eb0b87cd23db71072d39d6fe09667014227",
		contentSeedLen:  45,
		anchoredSeedSHA: "4c754bd0fbc75eadfec2fbb482d61eb0b87cd23db71072d39d6fe09667014227",
		anchoredSeedLen: 45,
		exitSimKey:      "f53eba304944abb9c56db73bc9abe073",
	},
	"responses_input_string": {
		currentHash:     "0f37830f88dfac38",
		legacyHash:      "fa9f711f4c69d52fe8060785f5bc16529c736308a8602646d1590ed6af675ffe",
		contentSeedSHA:  "fa9f711f4c69d52fe8060785f5bc16529c736308a8602646d1590ed6af675ffe",
		contentSeedLen:  65,
		anchoredSeedSHA: "fa9f711f4c69d52fe8060785f5bc16529c736308a8602646d1590ed6af675ffe",
		anchoredSeedLen: 65,
		exitSimKey:      "cfdae247d992b275a4512fd8a7a99f72",
	},
	"responses_input_image": {
		currentHash:     "d3a5356ed4b3a916",
		legacyHash:      "4942de0b0fa66b7a168d08ec08bce58572b53408a78942fac061bf7a834c47d8",
		contentSeedSHA:  "4942de0b0fa66b7a168d08ec08bce58572b53408a78942fac061bf7a834c47d8",
		contentSeedLen:  49288,
		anchoredSeedSHA: "4942de0b0fa66b7a168d08ec08bce58572b53408a78942fac061bf7a834c47d8",
		anchoredSeedLen: 49288,
		exitSimKey:      "b60ef7a088dd0e0f7346544732b45bde",
	},
	"responses_image_only_user": {
		currentHash:     "67533c67cdae432b",
		legacyHash:      "a75cfce7c0dbc5bf7295f3c797077466d8d4bd59228e2099b4e1a1ce4f585215",
		contentSeedSHA:  "a75cfce7c0dbc5bf7295f3c797077466d8d4bd59228e2099b4e1a1ce4f585215",
		contentSeedLen:  49248,
		anchoredSeedSHA: "a75cfce7c0dbc5bf7295f3c797077466d8d4bd59228e2099b4e1a1ce4f585215",
		anchoredSeedLen: 49248,
		exitSimKey:      "b315acedc7abd0fb4ad124d185f5991a",
	},
	"responses_ws_envelope_prompt_cache_key": {
		currentHash:     "0e505aeab6d77d48",
		legacyHash:      "a5ace32e395a49e15e2609996f12a2250b9d3d72168f38b2923618abde423920",
		contentSeedSHA:  "",
		contentSeedLen:  0,
		anchoredSeedSHA: "",
		anchoredSeedLen: 0,
		exitSimKey:      "a426e7489f7d80c768eee34e58ac69bf",
	},
	"responses_ws_envelope_no_key": {
		currentHash:     "",
		legacyHash:      "",
		contentSeedSHA:  "",
		contentSeedLen:  0,
		anchoredSeedSHA: "",
		anchoredSeedLen: 0,
		exitSimKey:      "",
	},
	"responses_leading_whitespace_key": {
		currentHash:     "78ee9193c91a02d2",
		legacyHash:      "402b0d7a7a67583154be8627ab7c1c60e8496936d839ba838b7cbce99ab9a5b2",
		contentSeedSHA:  "c75f15b8d959dd7c08a4b201404544b30d8970ca74b2acc294da7f24f2587312",
		contentSeedLen:  32,
		anchoredSeedSHA: "c75f15b8d959dd7c08a4b201404544b30d8970ca74b2acc294da7f24f2587312",
		anchoredSeedLen: 32,
		exitSimKey:      "00488bcba8843e4b9ec8ed45f9b09da8",
	},
	"chat_completions_system_user": {
		currentHash:     "afe464789d83251d",
		legacyHash:      "1fa0ddf2bf277787bd63454bb1808286195aff08fca954a256611c6773bd99f4",
		contentSeedSHA:  "1fa0ddf2bf277787bd63454bb1808286195aff08fca954a256611c6773bd99f4",
		contentSeedLen:  71,
		anchoredSeedSHA: "1fa0ddf2bf277787bd63454bb1808286195aff08fca954a256611c6773bd99f4",
		anchoredSeedLen: 71,
		exitSimKey:      "bf18b8a71ad60a65b41984c3e8b6d07f",
	},
	"chat_completions_developer_system_multi": {
		currentHash:     "2a241ad1521a2748",
		legacyHash:      "f5760f44d7e3c43a54608ada008c590f81ef4c49190c5ca5c89ff497b3c5ad93",
		contentSeedSHA:  "f5760f44d7e3c43a54608ada008c590f81ef4c49190c5ca5c89ff497b3c5ad93",
		contentSeedLen:  170,
		anchoredSeedSHA: "f5760f44d7e3c43a54608ada008c590f81ef4c49190c5ca5c89ff497b3c5ad93",
		anchoredSeedLen: 170,
		exitSimKey:      "548160cb160fed5f8485f24cf667b723",
	},
	"chat_completions_image_url": {
		currentHash:     "de77a76e7b8576a1",
		legacyHash:      "d4745eaf9e7c40351d2de92243cc4837e3ff12aabcad9b54d9feea708a01e84c",
		contentSeedSHA:  "d4745eaf9e7c40351d2de92243cc4837e3ff12aabcad9b54d9feea708a01e84c",
		contentSeedLen:  49308,
		anchoredSeedSHA: "d4745eaf9e7c40351d2de92243cc4837e3ff12aabcad9b54d9feea708a01e84c",
		anchoredSeedLen: 49308,
		exitSimKey:      "cc596a1844c4badc97f402a56cd4784a",
	},
	"chat_completions_long_multiturn": {
		currentHash:     "ef37b678c17965e2",
		legacyHash:      "bf3bd6759d4dd58d972d5ccf30fee54c1660df47d8743e8a89bdb2ef920af6e5",
		contentSeedSHA:  "bf3bd6759d4dd58d972d5ccf30fee54c1660df47d8743e8a89bdb2ef920af6e5",
		contentSeedLen:  106,
		anchoredSeedSHA: "bf3bd6759d4dd58d972d5ccf30fee54c1660df47d8743e8a89bdb2ef920af6e5",
		anchoredSeedLen: 106,
		exitSimKey:      "77f97740648f8de33971307beb373d62",
	},
	"chat_completions_tools_functions": {
		currentHash:     "5f035f2e57d578ad",
		legacyHash:      "1b1578e55f99bb58239a3772725f13ba9717d21e99392b50e611ea10c1fcffe2",
		contentSeedSHA:  "1b1578e55f99bb58239a3772725f13ba9717d21e99392b50e611ea10c1fcffe2",
		contentSeedLen:  298,
		anchoredSeedSHA: "1b1578e55f99bb58239a3772725f13ba9717d21e99392b50e611ea10c1fcffe2",
		anchoredSeedLen: 298,
		exitSimKey:      "25f7ffd5715bd1fa6722025c14378336",
	},
	"chat_completions_json_escapes": {
		currentHash:     "6f0be6c92a950b85",
		legacyHash:      "cd00b0fe24e1fabfd812e8c65a263cb4d4ef5297e6c43f15a3c571a9a9b1f2d6",
		contentSeedSHA:  "cd00b0fe24e1fabfd812e8c65a263cb4d4ef5297e6c43f15a3c571a9a9b1f2d6",
		contentSeedLen:  154,
		anchoredSeedSHA: "cd00b0fe24e1fabfd812e8c65a263cb4d4ef5297e6c43f15a3c571a9a9b1f2d6",
		anchoredSeedLen: 154,
		exitSimKey:      "e6ffbc170864939fb797f3500f76b2bc",
	},
	"chat_completions_trailing_space_and_unicode": {
		currentHash:     "afdb98227abc647e",
		legacyHash:      "d7118c499ece281cc69467c0126d104f1d2366181bd26cd289e4526c01def842",
		contentSeedSHA:  "d7118c499ece281cc69467c0126d104f1d2366181bd26cd289e4526c01def842",
		contentSeedLen:  76,
		anchoredSeedSHA: "d7118c499ece281cc69467c0126d104f1d2366181bd26cd289e4526c01def842",
		anchoredSeedLen: 76,
		exitSimKey:      "aa555544ff54d3c30473cd25b957853d",
	},
	"chat_completions_model_only": {
		currentHash:     "b3052eaa3fc82dd8",
		legacyHash:      "48fdb1c210a5e63c2291216154e5df19312e7a44fd7feb1cb08d0167e52605f9",
		contentSeedSHA:  "48fdb1c210a5e63c2291216154e5df19312e7a44fd7feb1cb08d0167e52605f9",
		contentSeedLen:  23,
		anchoredSeedSHA: "",
		anchoredSeedLen: 0,
		exitSimKey:      "",
	},
	"chat_completions_assistant_first": {
		currentHash:     "eebd98afd614be15",
		legacyHash:      "8670158cc5db617f4e977012f90f82a5541cd2cf94b3ba882607b78eb33f5d8b",
		contentSeedSHA:  "8670158cc5db617f4e977012f90f82a5541cd2cf94b3ba882607b78eb33f5d8b",
		contentSeedLen:  42,
		anchoredSeedSHA: "8670158cc5db617f4e977012f90f82a5541cd2cf94b3ba882607b78eb33f5d8b",
		anchoredSeedLen: 42,
		exitSimKey:      "6dd361c3e1b42a852f97add941fdecef",
	},
	"chat_completions_key_order_spaces": {
		currentHash:     "98aae401ebf0b877",
		legacyHash:      "173257ffe889a3895c976c2a3ffbd738c6e90346ac2a5623459dc4d31c229c81",
		contentSeedSHA:  "173257ffe889a3895c976c2a3ffbd738c6e90346ac2a5623459dc4d31c229c81",
		contentSeedLen:  45,
		anchoredSeedSHA: "173257ffe889a3895c976c2a3ffbd738c6e90346ac2a5623459dc4d31c229c81",
		anchoredSeedLen: 45,
		exitSimKey:      "437354202936964d8aab0e8b6c24a37b",
	},
	"header_session_id": {
		currentHash:     "14d1a33f2f2022e4",
		legacyHash:      "61b4f37a421282b5c57ca413467b3fdcfc7b01f32954c861f440510871bac3bc",
		contentSeedSHA:  "5d3c1cab8f48c5a58083db54b4e5e3fd326b6cd02ae27f81e53a941db7d1073f",
		contentSeedLen:  38,
		anchoredSeedSHA: "5d3c1cab8f48c5a58083db54b4e5e3fd326b6cd02ae27f81e53a941db7d1073f",
		anchoredSeedLen: 38,
		exitSimKey:      "6f381c94ee54abe9a1ddedbe1e2f64ee",
	},
	"header_conversation_id": {
		currentHash:     "4a4d3f4170bed222",
		legacyHash:      "96a022f360a5764e1fdde3309f8ac3774db9718a9bb2ae702d87fc6da798a8c3",
		contentSeedSHA:  "fed14a235d9afbdb25cde4abd22923bbe416c84fb043fde0f1551d9aed7338bf",
		contentSeedLen:  39,
		anchoredSeedSHA: "fed14a235d9afbdb25cde4abd22923bbe416c84fb043fde0f1551d9aed7338bf",
		anchoredSeedLen: 39,
		exitSimKey:      "7c10e76b4b56715505baee399cfcaf2b",
	},
	"header_x_session_affinity": {
		currentHash:     "199ea2d50c754943",
		legacyHash:      "249bcbaab22fe19341ece7ace0a6c8c05e68af1ef15b4164b071800ee469acf1",
		contentSeedSHA:  "fed14a235d9afbdb25cde4abd22923bbe416c84fb043fde0f1551d9aed7338bf",
		contentSeedLen:  39,
		anchoredSeedSHA: "fed14a235d9afbdb25cde4abd22923bbe416c84fb043fde0f1551d9aed7338bf",
		anchoredSeedLen: 39,
		exitSimKey:      "383a5825857966c2e10a3fe394fd2f31",
	},
	"grok_content_fallback": {
		currentHash:     "883f1eb6f8fbcb74",
		legacyHash:      "b5bf1ea6ddfc60eeead2450e92345442e522c6bdb2b244196242f630a4b25e87",
		contentSeedSHA:  "741cbf64656bc36580e7a16c91ba64a114dd09429e5bd950f89d1bd00db2ddb1",
		contentSeedLen:  69,
		anchoredSeedSHA: "741cbf64656bc36580e7a16c91ba64a114dd09429e5bd950f89d1bd00db2ddb1",
		anchoredSeedLen: 69,
		exitSimKey:      "67969fbba2672c3e8a3430f6250678bb",
	},
	"grok_chat_content_fallback": {
		currentHash:     "cedeaaf36abb5039",
		legacyHash:      "c9a3803a07388625c278ac98693e0a42922f1b51856b0f6a2e504e360fbd9d8a",
		contentSeedSHA:  "dde8bfe87c9477c24b5ee1dd47643aa62ef20e1cf7059d1656bd464dfd0548ab",
		contentSeedLen:  56,
		anchoredSeedSHA: "dde8bfe87c9477c24b5ee1dd47643aa62ef20e1cf7059d1656bd464dfd0548ab",
		anchoredSeedLen: 56,
		exitSimKey:      "077d390e781d9bc13164fcfa993b1904",
	},
	"grok_prompt_cache_key": {
		currentHash:     "648f6842b78821aa",
		legacyHash:      "7c98d07ec9c7018ed3ca90c321bd1f7ff4967010a134b176521ea99f6fa7b07e",
		contentSeedSHA:  "83ec60f60c64f560fd2a1e3a2e9f46728aaf4f7f009a671d06dde2d4a3669385",
		contentSeedLen:  31,
		anchoredSeedSHA: "83ec60f60c64f560fd2a1e3a2e9f46728aaf4f7f009a671d06dde2d4a3669385",
		anchoredSeedLen: 31,
		exitSimKey:      "436e458078104210fc4ddac71b95fc98",
	},
	"grok_previous_response_id": {
		currentHash:     "9fd09f88fcc6a14a",
		legacyHash:      "453291af3e0e1aa21540096271878b71317ad92d716de64f621aff90681919dc",
		contentSeedSHA:  "fcf3731f10436b4aa5bb76728b7fead257a580800e76505e9831c7e48daab210",
		contentSeedLen:  37,
		anchoredSeedSHA: "fcf3731f10436b4aa5bb76728b7fead257a580800e76505e9831c7e48daab210",
		anchoredSeedLen: 37,
		exitSimKey:      "948ae407310c2debf742423b22eff8b2",
	},
	"grok_previous_response_id_message_kind": {
		currentHash:     "91cb7a053593cdc0",
		legacyHash:      "2f1b6e33f5c585a3c8ac4ec3e2aef7968e5ca13dca395bc2c6f9f98240fcd426",
		contentSeedSHA:  "fcf3731f10436b4aa5bb76728b7fead257a580800e76505e9831c7e48daab210",
		contentSeedLen:  37,
		anchoredSeedSHA: "fcf3731f10436b4aa5bb76728b7fead257a580800e76505e9831c7e48daab210",
		anchoredSeedLen: 37,
		exitSimKey:      "0ea41c460fb2a9cddcd95166c042660c",
	},
	"grok_header_conv_id": {
		currentHash:     "14781aa96da784d8",
		legacyHash:      "79259505f939d9e8af183eaf8f83e8eed6268cc68ab5d7c1f5e8cb822133848c",
		contentSeedSHA:  "83ec60f60c64f560fd2a1e3a2e9f46728aaf4f7f009a671d06dde2d4a3669385",
		contentSeedLen:  31,
		anchoredSeedSHA: "83ec60f60c64f560fd2a1e3a2e9f46728aaf4f7f009a671d06dde2d4a3669385",
		anchoredSeedLen: 31,
		exitSimKey:      "0716a2c558c8852dacf50be40a0533d8",
	},
	"grok_no_model": {
		currentHash:     "2d09eeb6c44f6a15",
		legacyHash:      "09e7e1f9d4ae4a089a057dfbd4a09b3f3ebcf5301cebf6c5d484e8be79f34b6c",
		contentSeedSHA:  "d5aade86163f86be6dfb1f0bb94de2e11dbb64d0b70cba1b0193f143abd7c1f5",
		contentSeedLen:  33,
		anchoredSeedSHA: "d5aade86163f86be6dfb1f0bb94de2e11dbb64d0b70cba1b0193f143abd7c1f5",
		anchoredSeedLen: 33,
		exitSimKey:      "82e19966220b305cb31db5071d25497a",
	},
	"non_grok_with_grok_header": {
		currentHash:     "358ab3e4e5338f28",
		legacyHash:      "c75f15b8d959dd7c08a4b201404544b30d8970ca74b2acc294da7f24f2587312",
		contentSeedSHA:  "c75f15b8d959dd7c08a4b201404544b30d8970ca74b2acc294da7f24f2587312",
		contentSeedLen:  32,
		anchoredSeedSHA: "c75f15b8d959dd7c08a4b201404544b30d8970ca74b2acc294da7f24f2587312",
		anchoredSeedLen: 32,
		exitSimKey:      "e31bef1eb7e90d8b672a211ec231f34e",
	},
	"invalid_json": {
		currentHash:     "b3052eaa3fc82dd8",
		legacyHash:      "48fdb1c210a5e63c2291216154e5df19312e7a44fd7feb1cb08d0167e52605f9",
		contentSeedSHA:  "48fdb1c210a5e63c2291216154e5df19312e7a44fd7feb1cb08d0167e52605f9",
		contentSeedLen:  23,
		anchoredSeedSHA: "",
		anchoredSeedLen: 0,
		exitSimKey:      "",
	},
	"empty_body": {
		currentHash:     "",
		legacyHash:      "",
		contentSeedSHA:  "",
		contentSeedLen:  0,
		anchoredSeedSHA: "",
		anchoredSeedLen: 0,
		exitSimKey:      "",
	},
}

func TestOpenAISessionHashes_MatchPreMergeGolden(t *testing.T) {
	cases := openAISessionHashGoldenCases()
	if len(openAISessionHashGoldenExpected) != len(cases) {
		t.Fatalf("golden table has %d entries, cases %d", len(openAISessionHashGoldenExpected), len(cases))
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			want, ok := openAISessionHashGoldenExpected[tc.name]
			if !ok {
				t.Fatalf("missing golden for %s", tc.name)
			}
			got := computeOpenAISessionHashGolden(t, tc)
			if got != want {
				t.Fatalf("session hashes diverge from pre-merge golden (d29a2c65d)\n got: %#v\nwant: %#v", got, want)
			}
		})
	}
}
