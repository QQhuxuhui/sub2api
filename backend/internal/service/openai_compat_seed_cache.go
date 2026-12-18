package service

import (
	"container/list"
	"encoding/json"
	"sync"
)

const (
	compatSeedCacheMaxEntries    = 1024
	compatSeedCacheMaxBytes      = 32 << 20
	compatSeedCacheMaxEntryBytes = 64 << 10
)

// compatSeedCache 缓存 normalizeCompatSeedJSON 的结果。同一客户端的 tools 和系统提示
// 在每个请求里重复出现，规范化又是纯函数，用完整原文做 key 不会碰撞。
var compatSeedCache = newCompatSeedLRU(compatSeedCacheMaxEntries, compatSeedCacheMaxBytes, compatSeedCacheMaxEntryBytes)

type compatSeedLRUEntry struct {
	key   string
	value string
}

type compatSeedLRU struct {
	mu            sync.Mutex
	maxEntries    int
	maxBytes      int
	maxEntryBytes int
	bytes         int
	order         *list.List
	items         map[string]*list.Element
}

func newCompatSeedLRU(maxEntries, maxBytes, maxEntryBytes int) *compatSeedLRU {
	return &compatSeedLRU{
		maxEntries:    maxEntries,
		maxBytes:      maxBytes,
		maxEntryBytes: maxEntryBytes,
		order:         list.New(),
		items:         make(map[string]*list.Element),
	}
}

func (l *compatSeedLRU) get(raw json.RawMessage) (string, bool) {
	if len(raw) > l.maxEntryBytes {
		return "", false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	element, ok := l.items[string(raw)]
	if !ok {
		return "", false
	}
	l.order.MoveToFront(element)
	entry, _ := element.Value.(*compatSeedLRUEntry)
	return entry.value, true
}

func (l *compatSeedLRU) put(raw json.RawMessage, value string) {
	size := len(raw) + len(value)
	if size > l.maxEntryBytes {
		return
	}
	key := string(raw)
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.items[key]; ok {
		return
	}
	l.items[key] = l.order.PushFront(&compatSeedLRUEntry{key: key, value: value})
	l.bytes += size
	for len(l.items) > l.maxEntries || l.bytes > l.maxBytes {
		oldest := l.order.Back()
		entry, _ := oldest.Value.(*compatSeedLRUEntry)
		l.order.Remove(oldest)
		delete(l.items, entry.key)
		l.bytes -= len(entry.key) + len(entry.value)
	}
}
