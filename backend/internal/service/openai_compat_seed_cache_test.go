//go:build unit

package service

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func referenceSeed(body []byte) string {
	return deriveOpenAIContentSessionSeedWith(body, func(raw string) string {
		return computeCompatSeedJSON(json.RawMessage(raw))
	})
}

func seedSampleBodies() []string {
	large := strings.Repeat("x", 200<<10)
	spaced := "[" + strings.Repeat(" ", 200<<10) + `{"b":1,"a":2}]`
	return []string{
		``, `{}`, `[]`, `{`,
		`{"model":"m","tools":[{"b":1.50,"a":"<&>"}],"instructions":"i","input":"hi"}`,
		`{"model":"m","tools":[{"a":1,"a":2}],"input":[{"role":"system","content":"s"},{"role":"user","content":[{"type":"input_text","text":"t"}]}]}`,
		`{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":"u"},{"role":"system","content":"late"}]}`,
		`{"model":"m","functions":[{"n":12345678901234567890123}],"input":[{"type":"input_text","text":"t"}]}`,
		`{"model":"m","tools":[1,],"input":"x"}`,
		fmt.Sprintf(`{"model":"m","tools":[{"d":"%s"}],"input":[{"role":"user","content":[{"type":"input_image","image_url":"%s"}]}]}`, large, large),
		fmt.Sprintf(`{"model":"m","tools":%s,"input":[{"role":"system","content":"%s"},{"role":"developer","content":"%s"},{"role":"user","content":"%s"}]}`, spaced, large, large, large),
		"{\"model\":\"m\",\"tools\":[\"\xff\"],\"input\":\"x\"}",
	}
}

func TestDeriveOpenAIContentSessionSeed_CacheMatchesBaseline(t *testing.T) {
	for _, sample := range seedSampleBodies() {
		body := []byte(sample)
		want := referenceSeed(body)
		for round := 0; round < 2; round++ { // 第二轮命中进程缓存
			require.Equal(t, want, deriveOpenAIContentSessionSeed(body), "body prefix: %.80q", body)
		}
	}
}

func FuzzSessionSeedMatchesBaseline(f *testing.F) {
	for _, sample := range seedSampleBodies() {
		f.Add([]byte(sample))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		want := referenceSeed(body)
		require.Equal(t, want, deriveOpenAIContentSessionSeed(body))
	})
}

func TestCompatSeedLRU_Limits(t *testing.T) {
	t.Run("skips oversized entries", func(t *testing.T) {
		lru := newCompatSeedLRU(4, 1024, 10)
		lru.put(json.RawMessage("123456"), "12345")
		_, ok := lru.get(json.RawMessage("123456"))
		require.False(t, ok)
		require.Zero(t, lru.bytes)
	})
	t.Run("evicts oldest by entry count", func(t *testing.T) {
		lru := newCompatSeedLRU(2, 1024, 100)
		lru.put(json.RawMessage("a"), "1")
		lru.put(json.RawMessage("b"), "2")
		_, ok := lru.get(json.RawMessage("a")) // a 变成最新
		require.True(t, ok)
		lru.put(json.RawMessage("c"), "3")
		_, ok = lru.get(json.RawMessage("b"))
		require.False(t, ok)
		_, ok = lru.get(json.RawMessage("a"))
		require.True(t, ok)
		require.Equal(t, 4, lru.bytes)
	})
	t.Run("evicts by total bytes", func(t *testing.T) {
		lru := newCompatSeedLRU(100, 10, 10)
		for i := 0; i < 5; i++ {
			lru.put(json.RawMessage(fmt.Sprintf("k%d", i)), "vvv")
		}
		require.LessOrEqual(t, lru.bytes, 10)
		require.Equal(t, 2, len(lru.items))
	})
	t.Run("does not double count a repeated key", func(t *testing.T) {
		lru := newCompatSeedLRU(4, 100, 100)
		lru.put(json.RawMessage("a"), "1")
		lru.put(json.RawMessage("a"), "1")
		require.Equal(t, 2, lru.bytes)
	})
}

func TestCompatSeedLRU_ConcurrentUse(t *testing.T) {
	lru := newCompatSeedLRU(8, 1024, 64)
	done := make(chan struct{})
	for g := 0; g < 8; g++ {
		go func(seed int64) {
			defer func() { done <- struct{}{} }()
			rng := rand.New(rand.NewSource(seed))
			for i := 0; i < 2000; i++ {
				key := json.RawMessage(fmt.Sprintf("%d", rng.Intn(32)))
				if value, ok := lru.get(key); ok {
					require.Equal(t, "v"+string(key), value)
				} else {
					lru.put(key, "v"+string(key))
				}
			}
		}(int64(g))
	}
	for g := 0; g < 8; g++ {
		<-done
	}
}
