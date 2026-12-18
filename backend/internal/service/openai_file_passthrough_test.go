package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// ---- 桩 ----

type filePassthroughTestRepo struct {
	schedulerTestOpenAIAccountRepo
	mu        sync.Mutex
	fresh     map[int64]*Account // GetByID 返回的「数据库最新」记录，缺省用 accounts
	listErr   error
	getErr    error
	listCalls int
}

func (r *filePassthroughTestRepo) ListByGroup(ctx context.Context, groupID int64) ([]Account, error) {
	r.mu.Lock()
	r.listCalls++
	r.mu.Unlock()
	if r.listErr != nil {
		return nil, r.listErr
	}
	var out []Account
	for _, acc := range r.accounts {
		if acc.Status == StatusActive && acc.matchesSchedulingGroup(&groupID) {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (r *filePassthroughTestRepo) GetByID(ctx context.Context, id int64) (*Account, error) {
	if r.getErr != nil {
		return nil, r.getErr
	}
	if acc, ok := r.fresh[id]; ok {
		cp := *acc
		return &cp, nil
	}
	for i := range r.accounts {
		if r.accounts[i].ID == id {
			cp := r.accounts[i]
			return &cp, nil
		}
	}
	return nil, ErrAccountNotFound
}

type filePassthroughTestUpstream struct {
	HTTPUpstream
	mu       sync.Mutex
	requests []*http.Request
	bodies   [][]byte
}

func (u *filePassthroughTestUpstream) Do(req *http.Request, proxyURL string, accountID int64, accountConcurrency int) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		body = b
	}
	u.mu.Lock()
	u.requests = append(u.requests, req)
	u.bodies = append(u.bodies, body)
	u.mu.Unlock()
	out, err := http.NewRequestWithContext(req.Context(), req.Method, req.URL.String(), strings.NewReader(string(body)))
	if err != nil {
		return nil, err
	}
	out.Header = req.Header.Clone()
	return http.DefaultClient.Do(out)
}

const filePassthroughTestGroup = int64(95001)

func newFilePassthroughTestAccount(id int64, priority int, base, key string, flagged bool) Account {
	acc := newOpenAIImageSizeTestAccount(id, priority)
	acc.GroupIDs = []int64{filePassthroughTestGroup}
	acc.Credentials = map[string]any{"base_url": base, "api_key": key}
	if flagged {
		acc.Extra[AccountExtraOpenAIFilesPassthrough] = true
	}
	return acc
}

func newFilePassthroughTestService(accounts []Account) (*OpenAIGatewayService, *filePassthroughTestRepo, *filePassthroughTestUpstream) {
	svc := newOpenAIImageSizeSchedulerTestService(openAIImageSizeSchedulerModes[0], accounts, nil, schedulerTestConcurrencyCache{})
	svc.cfg.Security.URLAllowlist.AllowInsecureHTTP = true
	repo := &filePassthroughTestRepo{schedulerTestOpenAIAccountRepo: schedulerTestOpenAIAccountRepo{accounts: accounts}, fresh: map[int64]*Account{}}
	svc.accountRepo = repo
	up := &filePassthroughTestUpstream{}
	svc.httpUpstream = up
	return svc, repo, up
}

func filePassthroughTestAPIKey() *APIKey {
	gid := filePassthroughTestGroup
	return &APIKey{ID: 7001, GroupID: &gid, Group: &Group{ID: gid, Platform: PlatformOpenAI}}
}

// fakeXiong 模拟 xiong：按 key 隔离文件，回 file-sub2-<hex>，expires_at=now+3600。
type fakeXiong struct {
	mu       sync.Mutex
	files    map[string]string // upstream id -> key
	seq      int
	deleted  []string
	status   int
	response string
	expires  string
}

func (f *fakeXiong) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/v1/files"):
			_, _ = io.ReadAll(r.Body)
			if f.status != 0 {
				w.WriteHeader(f.status)
				_, _ = w.Write([]byte(f.response))
				return
			}
			f.seq++
			id := "file-sub2-" + strings.Repeat("ab", 11) + string(rune('a'+f.seq))
			f.files[id] = key
			exp := f.expires
			if exp == "" {
				exp = int64String(time.Now().Add(time.Hour).Unix())
			}
			_, _ = w.Write([]byte(`{"id":"` + id + `","object":"file","bytes":3,"expires_at":` + exp + `,"filename":"video.mp4","purpose":"user_data","status":"processed"}`))
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/v1/files/"):
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			if owner, ok := f.files[id]; !ok || owner != key {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(f.files, id)
			f.deleted = append(f.deleted, id)
			_, _ = w.Write([]byte(`{"id":"` + id + `","deleted":true}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func int64String(v int64) string { return strconv.FormatInt(v, 10) }

func uploadTestVideo(t *testing.T, svc *OpenAIGatewayService, apiKey *APIKey) (int, []byte, bool) {
	t.Helper()
	body := "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"v.mp4\"\r\n\r\nabc\r\n--b--\r\n"
	return svc.UploadOpenAIFilePassthrough(context.Background(), apiKey, OpenAIEndpointCapabilityChatCompletions, strings.NewReader(body), "multipart/form-data; boundary=b", int64(len(body)), "codex_cli_rs/0.177.4")
}

// ---- 文件号 ----

func TestOpenAIFilePassthroughIDFormat(t *testing.T) {
	for i := 0; i < 2000; i++ {
		id, err := NewOpenAIFilePassthroughID()
		require.NoError(t, err)
		require.Len(t, id, 29)
		require.True(t, strings.HasPrefix(id, "file-"))
		require.True(t, IsOpenAIFilePassthroughID(id), id)
	}
	id, _ := NewOpenAIFilePassthroughID()
	broken := id[:len(id)-1] + string(map[bool]byte{true: 'A', false: 'B'}[id[len(id)-1] != 'A'])
	require.False(t, IsOpenAIFilePassthroughID(broken), "a wrong checksum is not ours")
	require.False(t, IsOpenAIFilePassthroughID("file-sub2-cd19e32689ded53af528b9cf"))
	require.False(t, IsOpenAIFilePassthroughID("file-abc"))
	// 最大摘要值也编码成定长 4 位
	require.Len(t, openAIFileIDChecksum("zzzzzzzzzzzzzzzzzzzz"), 4)
}

func TestValidOpenAIUpstreamFileID(t *testing.T) {
	require.True(t, validOpenAIUpstreamFileID("file-sub2-cd19e32689ded53af528b9cf"))
	require.False(t, validOpenAIUpstreamFileID("file-1234567890123456"), "all digits rejected")
	require.False(t, validOpenAIUpstreamFileID("123"))
	require.False(t, validOpenAIUpstreamFileID("file-short"))
	require.False(t, validOpenAIUpstreamFileID("file-has space in it 1234"))
}

// ---- 目标 ----

func TestOpenAIFilePassthroughTarget(t *testing.T) {
	svc, _, _ := newFilePassthroughTestService(nil)
	mk := func(base, key string) *Account {
		acc := newFilePassthroughTestAccount(1, 0, base, key, true)
		return &acc
	}
	cases := []struct{ base, want string }{
		{"https://x.example/", "https://x.example/v1/files"},
		{"https://x.example/v1", "https://x.example/v1/files"},
		{"https://x.example/v1/responses", "https://x.example/v1/files"},
		{"https://x.example/api/v1/responses?region=cn", "https://x.example/api/v1/files?region=cn"},
	}
	for _, c := range cases {
		target, err := svc.openAIFilePassthroughTargetFor(mk(c.base, "k"))
		require.NoError(t, err, c.base)
		require.Equal(t, c.want, target.filesURL, c.base)
	}
	target, _ := svc.openAIFilePassthroughTargetFor(mk("https://x.example/v1?region=cn", "k"))
	require.Equal(t, "https://x.example/v1/files/file-sub2-abc?region=cn", target.fileURL("file-sub2-abc"))

	for _, bad := range []*Account{mk("", "k"), mk("   ", "k"), mk("https://x.example", "")} {
		_, err := svc.openAIFilePassthroughTargetFor(bad)
		require.Error(t, err)
	}
	svc.cfg.Security.URLAllowlist.Enabled = true
	svc.cfg.Security.URLAllowlist.UpstreamHosts = []string{"allowed.example"}
	_, err := svc.openAIFilePassthroughTargetFor(mk("https://x.example", "k"))
	require.Error(t, err, "url_allowlist rejects")

	a, _ := svc.openAIFilePassthroughTargetFor(mk("https://allowed.example", "k1"))
	b, _ := svc.openAIFilePassthroughTargetFor(mk("https://allowed.example", "k2"))
	require.NotEqual(t, a.fp, b.fp, "a key change changes the fingerprint")
}

func TestAccountOpenAIFilesPassthroughEnabled(t *testing.T) {
	acc := newFilePassthroughTestAccount(1, 0, "https://x", "k", true)
	require.True(t, acc.OpenAIFilesPassthroughEnabled())
	acc.Type = AccountTypeOAuth
	require.False(t, acc.OpenAIFilesPassthroughEnabled(), "only api key accounts")
	plain := newFilePassthroughTestAccount(2, 0, "https://x", "k", false)
	require.False(t, plain.OpenAIFilesPassthroughEnabled())
}

func TestNormalizeOpenAIUpdateExtraKeepsFilesPassthrough(t *testing.T) {
	account := &Account{Platform: PlatformOpenAI, Extra: map[string]any{AccountExtraOpenAIFilesPassthrough: true}}
	normalized, err := normalizeOpenAILongContextBillingUpdateExtra(account, &UpdateAccountInput{Extra: map[string]any{"openai_passthrough": true}})
	require.NoError(t, err)
	require.Equal(t, true, normalized[AccountExtraOpenAIFilesPassthrough])
	normalized, err = normalizeOpenAILongContextBillingUpdateExtra(account, &UpdateAccountInput{Extra: map[string]any{AccountExtraOpenAIFilesPassthrough: false}})
	require.NoError(t, err)
	require.Equal(t, false, normalized[AccountExtraOpenAIFilesPassthrough])
}

// ---- 存储 ----

func TestMemoryOpenAIFilePassthroughStore(t *testing.T) {
	store := NewMemoryOpenAIFilePassthroughStore()
	ctx := context.Background()
	require.ErrorIs(t, store.Put(ctx, 1, "f", OpenAIFilePassthroughRecord{}, 0), ErrOpenAIFilePassthroughExpired)
	require.NoError(t, store.Put(ctx, 1, "f", OpenAIFilePassthroughRecord{AccountID: 9}, 50*time.Millisecond))
	rec, err := store.Get(ctx, 1, "f")
	require.NoError(t, err)
	require.EqualValues(t, 9, rec.AccountID)
	rec, _ = store.Get(ctx, 2, "f")
	require.Nil(t, rec, "isolated per downstream api key")
	time.Sleep(80 * time.Millisecond)
	rec, _ = store.Get(ctx, 1, "f")
	require.Nil(t, rec, "expired")
}

// ---- 组开关 ----

func TestOpenAIFilesPassthroughEnabledForAPIKey(t *testing.T) {
	flagged := newFilePassthroughTestAccount(1, 0, "https://x", "k", true)
	flagged.Schedulable = false // 关闭调度仍算启用
	svc, repo, _ := newFilePassthroughTestService([]Account{flagged})
	enabled, err := svc.OpenAIFilesPassthroughEnabledForAPIKey(context.Background(), filePassthroughTestAPIKey())
	require.NoError(t, err)
	require.True(t, enabled)

	svc2, repo2, _ := newFilePassthroughTestService(nil)
	repo2.listErr = errors.New("db down")
	_, err = svc2.OpenAIFilesPassthroughEnabledForAPIKey(context.Background(), filePassthroughTestAPIKey())
	require.Error(t, err, "lookup failures are not treated as disabled")
	repo2.listErr = nil
	enabled, err = svc2.OpenAIFilesPassthroughEnabledForAPIKey(context.Background(), filePassthroughTestAPIKey())
	require.NoError(t, err)
	require.False(t, enabled, "errors are not cached")
	_ = repo
}

// ---- 上传 / 删除 ----

func TestUploadOpenAIFilePassthrough_EndToEnd(t *testing.T) {
	x := &fakeXiong{files: map[string]string{}}
	srv := httptest.NewServer(x.handler(t))
	defer srv.Close()
	a := newFilePassthroughTestAccount(1, 0, srv.URL, "key-a", true)
	plain := newFilePassthroughTestAccount(2, 0, srv.URL, "key-p", false)
	svc, _, up := newFilePassthroughTestService([]Account{plain, a})
	apiKey := filePassthroughTestAPIKey()

	status, body, handled := uploadTestVideo(t, svc, apiKey)
	require.True(t, handled)
	require.Equal(t, http.StatusOK, status, string(body))
	ourID := gjson.GetBytes(body, "id").String()
	require.True(t, IsOpenAIFilePassthroughID(ourID), string(body))
	require.NotContains(t, string(body), "file-sub2-")
	require.Len(t, up.requests, 1)
	require.Equal(t, "Bearer key-a", up.requests[0].Header.Get("Authorization"), "only the flagged account receives files")
	require.Equal(t, "codex_cli_rs/0.177.4", up.requests[0].Header.Get("User-Agent"))

	rec, err := svc.openAIFilePassthroughStore().Get(context.Background(), apiKey.ID, ourID)
	require.NoError(t, err)
	require.EqualValues(t, a.ID, rec.AccountID)
	require.EqualValues(t, rec.ExpiresAt, gjson.GetBytes(body, "expires_at").Int(), "client expires_at matches the record")

	other := filePassthroughTestAPIKey()
	other.ID = 7002
	status, _, handled = svc.DeleteOpenAIFilePassthrough(context.Background(), other, ourID)
	require.True(t, handled)
	require.Equal(t, http.StatusNotFound, status, "another key cannot see the file")

	status, body, handled = svc.DeleteOpenAIFilePassthrough(context.Background(), apiKey, ourID)
	require.True(t, handled)
	require.Equal(t, http.StatusOK, status, string(body))
	require.Len(t, x.deleted, 1)
	rec, _ = svc.openAIFilePassthroughStore().Get(context.Background(), apiKey.ID, ourID)
	require.Nil(t, rec)

	_, _, handled = svc.DeleteOpenAIFilePassthrough(context.Background(), apiKey, "file-notours-abcdefgh")
	require.False(t, handled, "foreign ids fall through")
}

func TestUploadOpenAIFilePassthrough_Failures(t *testing.T) {
	apiKey := filePassthroughTestAPIKey()

	t.Run("group without flagged accounts keeps the old path", func(t *testing.T) {
		svc, _, _ := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, "https://x", "k", false)})
		_, _, handled := uploadTestVideo(t, svc, apiKey)
		require.False(t, handled)
	})
	t.Run("too large by content length", func(t *testing.T) {
		svc, _, up := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, "https://x", "k", true)})
		status, _, handled := svc.UploadOpenAIFilePassthrough(context.Background(), apiKey, "", strings.NewReader("x"), "multipart/form-data", openAIFilePassthroughMaxUploadBytes+1, "")
		require.True(t, handled)
		require.Equal(t, http.StatusRequestEntityTooLarge, status)
		require.Empty(t, up.requests)
	})
	t.Run("too large while streaming", func(t *testing.T) {
		x := &fakeXiong{files: map[string]string{}}
		srv := httptest.NewServer(x.handler(t))
		defer srv.Close()
		svc, _, _ := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, srv.URL, "k", true)})
		big := strings.NewReader(strings.Repeat("x", int(openAIFilePassthroughMaxUploadBytes)+10))
		status, _, handled := svc.UploadOpenAIFilePassthrough(context.Background(), apiKey, "", big, "multipart/form-data", -1, "")
		require.True(t, handled)
		require.Equal(t, http.StatusRequestEntityTooLarge, status)
	})
	t.Run("flagged but unschedulable is 503", func(t *testing.T) {
		acc := newFilePassthroughTestAccount(1, 0, "https://x", "k", true)
		acc.Schedulable = false
		svc, _, _ := newFilePassthroughTestService([]Account{acc})
		status, _, handled := uploadTestVideo(t, svc, apiKey)
		require.True(t, handled)
		require.Equal(t, http.StatusServiceUnavailable, status)
	})
	t.Run("group lookup error is 503", func(t *testing.T) {
		svc, repo, _ := newFilePassthroughTestService(nil)
		repo.listErr = errors.New("db down")
		status, _, handled := uploadTestVideo(t, svc, apiKey)
		require.True(t, handled)
		require.Equal(t, http.StatusServiceUnavailable, status)
	})
	t.Run("database has a new key while the snapshot is stale", func(t *testing.T) {
		acc := newFilePassthroughTestAccount(1, 0, "https://x", "old", true)
		svc, repo, up := newFilePassthroughTestService([]Account{acc})
		fresh := newFilePassthroughTestAccount(1, 0, "https://x", "new", true)
		repo.fresh[1] = &fresh
		status, _, _ := uploadTestVideo(t, svc, apiKey)
		require.Equal(t, http.StatusServiceUnavailable, status)
		require.Empty(t, up.requests, "nothing is sent with the stale key")
	})
	t.Run("upstream errors are reworded", func(t *testing.T) {
		x := &fakeXiong{files: map[string]string{}, status: http.StatusBadRequest, response: `{"error":{"message":"sub2api: bad file"}}`}
		srv := httptest.NewServer(x.handler(t))
		defer srv.Close()
		svc, _, _ := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, srv.URL, "k", true)})
		status, body, _ := uploadTestVideo(t, svc, apiKey)
		require.Equal(t, http.StatusBadRequest, status)
		require.NotContains(t, string(body), "sub2api")
		x.status = http.StatusServiceUnavailable
		status, _, _ = uploadTestVideo(t, svc, apiKey)
		require.Equal(t, http.StatusBadGateway, status)
	})
	t.Run("already expired upload fails and is cleaned up", func(t *testing.T) {
		x := &fakeXiong{files: map[string]string{}, expires: "1000"}
		srv := httptest.NewServer(x.handler(t))
		defer srv.Close()
		svc, _, _ := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, srv.URL, "k", true)})
		status, _, _ := uploadTestVideo(t, svc, apiKey)
		require.Equal(t, http.StatusBadGateway, status)
		require.Len(t, x.deleted, 1)
	})
	t.Run("long expiry is capped at 24h", func(t *testing.T) {
		x := &fakeXiong{files: map[string]string{}, expires: int64String(time.Now().Add(72 * time.Hour).Unix())}
		srv := httptest.NewServer(x.handler(t))
		defer srv.Close()
		svc, _, _ := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, srv.URL, "k", true)})
		status, body, _ := uploadTestVideo(t, svc, apiKey)
		require.Equal(t, http.StatusOK, status)
		require.LessOrEqual(t, gjson.GetBytes(body, "expires_at").Int(), time.Now().Add(24*time.Hour+time.Minute).Unix())
	})
}

func TestDeleteOpenAIFilePassthrough_StateTable(t *testing.T) {
	apiKey := filePassthroughTestAPIKey()
	ctx := context.Background()
	acc := newFilePassthroughTestAccount(1, 0, "https://x.example", "k", true)
	setup := func() (*OpenAIGatewayService, *filePassthroughTestRepo, string) {
		svc, repo, _ := newFilePassthroughTestService([]Account{acc})
		target, _ := svc.openAIFilePassthroughTargetFor(&acc)
		id, _ := NewOpenAIFilePassthroughID()
		require.NoError(t, svc.openAIFilePassthroughStore().Put(ctx, apiKey.ID, id, OpenAIFilePassthroughRecord{AccountID: 1, UpstreamFileID: "file-sub2-0123456789abcdef01234567", GroupID: filePassthroughTestGroup, UpstreamFP: target.fp}, time.Hour))
		return svc, repo, id
	}

	svc, repo, id := setup()
	repo.getErr = errors.New("db down")
	status, _, _ := svc.DeleteOpenAIFilePassthrough(ctx, apiKey, id)
	require.Equal(t, http.StatusServiceUnavailable, status)
	rec, _ := svc.openAIFilePassthroughStore().Get(ctx, apiKey.ID, id)
	require.NotNil(t, rec, "kept on transient errors")

	svc, repo, id = setup()
	disabled := acc
	disabled.Status = StatusDisabled
	repo.fresh[1] = &disabled
	status, _, _ = svc.DeleteOpenAIFilePassthrough(ctx, apiKey, id)
	require.Equal(t, http.StatusServiceUnavailable, status, "a disabled account is temporary")

	svc, repo, id = setup()
	rekeyed := newFilePassthroughTestAccount(1, 0, "https://x.example", "new", true)
	repo.fresh[1] = &rekeyed
	status, _, _ = svc.DeleteOpenAIFilePassthrough(ctx, apiKey, id)
	require.Equal(t, http.StatusOK, status, "a changed key voids our id")
	rec, _ = svc.openAIFilePassthroughStore().Get(ctx, apiKey.ID, id)
	require.Nil(t, rec)

	svc, repo, id = setup()
	repo.accounts = nil
	status, _, _ = svc.DeleteOpenAIFilePassthrough(ctx, apiKey, id)
	require.Equal(t, http.StatusOK, status, "a deleted account voids our id")

	svc, _, _ = setup()
	missing, _ := NewOpenAIFilePassthroughID()
	status, _, _ = svc.DeleteOpenAIFilePassthrough(ctx, apiKey, missing)
	require.Equal(t, http.StatusNotFound, status)
}

// ---- Responses 分流 / 钉号 ----

func TestResolveOpenAIFilePassthroughRefs(t *testing.T) {
	ctx := context.Background()
	apiKey := filePassthroughTestAPIKey()
	a := newFilePassthroughTestAccount(1, 0, "https://x.example", "ka", true)
	b := newFilePassthroughTestAccount(2, 0, "https://x.example", "kb", true)
	svc, repo, _ := newFilePassthroughTestService([]Account{a, b})
	put := func(acc Account, upstream string) string {
		target, _ := svc.openAIFilePassthroughTargetFor(&acc)
		id, _ := NewOpenAIFilePassthroughID()
		require.NoError(t, svc.openAIFilePassthroughStore().Put(ctx, apiKey.ID, id, OpenAIFilePassthroughRecord{AccountID: acc.ID, UpstreamFileID: upstream, GroupID: filePassthroughTestGroup, UpstreamFP: target.fp}, time.Hour))
		return id
	}
	none := func(string) bool { return false }
	ida := put(a, "file-sub2-aaaaaaaaaaaaaaaaaaaaaaaa")
	ida2 := put(a, "file-sub2-cccccccccccccccccccccccc")
	idb := put(b, "file-sub2-bbbbbbbbbbbbbbbbbbbbbbbb")

	res := svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{ida, ida2}, none)
	require.True(t, res.Pinned)
	require.EqualValues(t, 1, res.AccountID)
	require.Equal(t, "file-sub2-aaaaaaaaaaaaaaaaaaaaaaaa", res.Swaps[ida])

	require.Equal(t, http.StatusNotFound, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{ida, idb}, none).Status, "two owners")
	require.Equal(t, http.StatusNotFound, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{ida, "file-foreign"}, none).Status, "mixed refs")
	missing, _ := NewOpenAIFilePassthroughID()
	require.Equal(t, http.StatusNotFound, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{missing}, none).Status, "ours but unknown never falls back")
	require.False(t, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{"file-foreign"}, none).Pinned)
	require.Zero(t, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{"file-foreign"}, none).Status)

	other := filePassthroughTestAPIKey()
	other.ID = 9999
	require.Equal(t, http.StatusNotFound, svc.ResolveOpenAIFilePassthroughRefs(ctx, other, []string{ida}, none).Status, "another key")
	moved := filePassthroughTestAPIKey()
	g := int64(1)
	moved.GroupID = &g
	require.Equal(t, http.StatusNotFound, svc.ResolveOpenAIFilePassthroughRefs(ctx, moved, []string{ida}, none).Status, "group changed")

	repo.getErr = errors.New("db down")
	require.Equal(t, http.StatusServiceUnavailable, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{ida}, none).Status)
	repo.getErr = nil
	rekeyed := newFilePassthroughTestAccount(1, 0, "https://x.example", "changed", true)
	repo.fresh[1] = &rekeyed
	require.Equal(t, http.StatusNotFound, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{ida}, none).Status, "credentials changed")
	nobase := newFilePassthroughTestAccount(1, 0, "", "ka", true)
	repo.fresh[1] = &nobase
	require.Equal(t, http.StatusServiceUnavailable, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{ida}, none).Status)
	delete(repo.fresh, 1)

	short := put(a, "file-sub2-dddddddddddddddd")
	long := put(a, "file-sub2-dddddddddddddddd1234")
	require.Equal(t, http.StatusNotFound, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{short, long}, none).Status, "prefix overlap unsupported")
}

func TestOpenAIVideoReferenceRewrite(t *testing.T) {
	body := []byte(`{"model":"m","tools":[{"type":"video_read"}],"input":[{"role":"user","content":[{"type":"input_text","text":"hi file-OURS"},{"type":"\u0069nput_video_reference","execution":"server","file_id":"file-OURS"}]}]}`)
	require.Equal(t, []string{"file-OURS"}, OpenAIVideoReferenceFileIDs(body), "escaped type is decoded")
	out, err := RewriteOpenAIFilePassthroughBody(body, map[string]string{"file-OURS": "file-sub2-up"})
	require.NoError(t, err)
	require.Equal(t, "file-sub2-up", gjson.GetBytes(out, "input.0.content.1.file_id").String())
	require.Equal(t, "hi file-OURS", gjson.GetBytes(out, "input.0.content.0.text").String(), "only file_id is touched")
}

func TestSelectAccountWithScheduler_FilePinOnlyOwner(t *testing.T) {
	for _, mode := range openAIImageSizeSchedulerModes {
		t.Run(mode.name, func(t *testing.T) {
			owner := newFilePassthroughTestAccount(1, 9, "https://x.example", "k", true)
			better := newFilePassthroughTestAccount(2, 0, "https://x.example", "k2", true)
			plain := newFilePassthroughTestAccount(3, 0, "https://x.example", "k3", false)
			svc := newOpenAIImageSizeSchedulerTestService(mode, []Account{owner, better, plain}, nil, schedulerTestConcurrencyCache{})
			target, _ := svc.openAIFilePassthroughTargetFor(&owner)
			gid := filePassthroughTestGroup
			ctx := svc.WithOpenAIFilePassthroughPin(context.Background(), &gid, owner.ID, target.fp)
			for i := 0; i < 10; i++ {
				require.Equal(t, owner.ID, selectOpenAIParallelToolTestAccount(t, svc, ctx, gid, ""))
			}
			// 指纹变了（换 key）后不再可选
			stale := svc.WithOpenAIFilePassthroughPin(context.Background(), &gid, owner.ID, "deadbeefdeadbeef")
			_, _, err := svc.SelectAccountWithScheduler(stale, &gid, "", "", "gpt-5.4", nil, OpenAIUpstreamTransportAny, false)
			require.Error(t, err)
			// 他组账号不可选
			otherGroup := int64(1)
			wrong := svc.WithOpenAIFilePassthroughPin(context.Background(), &otherGroup, owner.ID, target.fp)
			_, _, err = svc.SelectAccountWithScheduler(wrong, &gid, "", "", "gpt-5.4", nil, OpenAIUpstreamTransportAny, false)
			require.Error(t, err)
		})
	}
}

func TestRecheckOpenAIFilePinAccount(t *testing.T) {
	owner := newFilePassthroughTestAccount(1, 0, "https://x.example", "k", true)
	svc, repo, _ := newFilePassthroughTestService([]Account{owner})
	target, _ := svc.openAIFilePassthroughTargetFor(&owner)
	gid := filePassthroughTestGroup
	ctx := svc.WithOpenAIFilePassthroughPin(context.Background(), &gid, owner.ID, target.fp)

	_, _, _, ok := svc.RecheckOpenAIFilePinAccount(ctx, &owner, "gpt-5.4", "")
	require.True(t, ok)

	disabled := owner
	disabled.Status = StatusDisabled
	repo.fresh[1] = &disabled
	status, _, _, ok := svc.RecheckOpenAIFilePinAccount(ctx, &owner, "gpt-5.4", "")
	require.False(t, ok)
	require.Equal(t, http.StatusServiceUnavailable, status, "database says disabled though the snapshot is fresh")

	limited := owner
	reset := time.Now().Add(time.Minute)
	limited.RateLimitResetAt = &reset
	repo.fresh[1] = &limited
	status, _, _, ok = svc.RecheckOpenAIFilePinAccount(ctx, &owner, "gpt-5.4", "")
	require.False(t, ok)
	require.Equal(t, http.StatusTooManyRequests, status)

	delete(repo.fresh, 1)
	other := newFilePassthroughTestAccount(2, 0, "https://x.example", "k", true)
	status, _, _, ok = svc.RecheckOpenAIFilePinAccount(ctx, &other, "gpt-5.4", "")
	require.False(t, ok, "the forward object must be the pinned account")
	require.Equal(t, http.StatusServiceUnavailable, status)

	paused := owner
	paused.Extra = map[string]any{AccountExtraOpenAIFilesPassthrough: true, "auto_pause_5h_threshold": 0.5}
	paused.Extra["codex_5h_used_percent"] = 90.0
	repo.fresh[1] = &paused
	status, _, _, _ = svc.RecheckOpenAIFilePinAccount(ctx, &owner, "gpt-5.4", "")
	require.Contains(t, []int{0, http.StatusTooManyRequests}, status)
}

func TestFilePassthroughInstructionsRestore(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	owner := newFilePassthroughTestAccount(1, 0, "https://x", "k", true)
	MarkOpenAIFilePassthroughInstructions(c, owner.ID, []byte(`{"model":"m","instructions":"be brief"}`))
	r := newOpenAIResponseModelRewrite(c, &owner, "m", "m")
	out := r.applyJSON([]byte(`{"type":"response.created","response":{"instructions":"[Server Video Inspection Protocol] __sub2api_video_read","model":"m"}}`))
	require.Equal(t, "be brief", gjson.GetBytes(out, "response.instructions").String())

	MarkOpenAIFilePassthroughInstructions(c, owner.ID, []byte(`{"model":"m"}`))
	r = newOpenAIResponseModelRewrite(c, &owner, "m", "m")
	out = r.applyJSON([]byte(`{"instructions":"[Server Video Inspection Protocol]","model":"m"}`))
	require.Equal(t, gjson.Null, gjson.GetBytes(out, "instructions").Type)

	otherAcc := newFilePassthroughTestAccount(2, 0, "https://x", "k", true)
	r = newOpenAIResponseModelRewrite(c, &otherAcc, "m", "m")
	out = r.applyJSON([]byte(`{"instructions":"keep","model":"m"}`))
	require.Equal(t, "keep", gjson.GetBytes(out, "instructions").String(), "only the pinned account is restored")
}

func TestRewriteOpenAIFilePassthroughBody_MultipleAndDuplicate(t *testing.T) {
	body := []byte(`{"model":"m","input":[ {"role":"system","content":"x"},
	  {"role":"user","content":[{"type":"input_text","text":"a \"q\" file-A"},{"type":"input_video_reference","file_id" : "file-A","execution":"server"}]},
	  {"role":"user","content":[{"file_id":"file-A","type":"input_video_reference"},{"type":"input_video_reference","file_id":"file-B"}]}]}`)
	out, err := RewriteOpenAIFilePassthroughBody(body, map[string]string{"file-A": "file-sub2-up-a", "file-B": "file-sub2-up-b"})
	require.NoError(t, err)
	require.True(t, gjson.ValidBytes(out))
	require.Equal(t, "file-sub2-up-a", gjson.GetBytes(out, "input.1.content.1.file_id").String())
	require.Equal(t, "file-sub2-up-a", gjson.GetBytes(out, "input.2.content.0.file_id").String())
	require.Equal(t, "file-sub2-up-b", gjson.GetBytes(out, "input.2.content.1.file_id").String())
	require.Equal(t, `a "q" file-A`, gjson.GetBytes(out, "input.1.content.0.text").String(), "text untouched")

	// 大量重复引用：改写只线性复制一遍
	var b strings.Builder
	b.WriteString(`{"input":[{"role":"user","content":[`)
	for i := 0; i < 5000; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`{"type":"input_video_reference","file_id":"file-A"}`)
	}
	b.WriteString(`]}]}`)
	big := []byte(b.String())
	start := time.Now()
	out, err = RewriteOpenAIFilePassthroughBody(big, map[string]string{"file-A": "file-sub2-up-a"})
	require.NoError(t, err)
	require.Less(t, time.Since(start), 2*time.Second)
	require.Equal(t, 5000, strings.Count(string(out), "file-sub2-up-a"))
}

func TestResolveOpenAIFilePassthroughRefs_EveryRecordFingerprintChecked(t *testing.T) {
	ctx := context.Background()
	apiKey := filePassthroughTestAPIKey()
	oldAcc := newFilePassthroughTestAccount(1, 0, "https://x.example", "old", true)
	newAcc := newFilePassthroughTestAccount(1, 0, "https://x.example", "new", true)
	svc, _, _ := newFilePassthroughTestService([]Account{newAcc})
	put := func(acc Account, upstream string) string {
		fp, _ := svc.OpenAIFilePassthroughFingerprint(&acc)
		id, _ := NewOpenAIFilePassthroughID()
		require.NoError(t, svc.openAIFilePassthroughStore().Put(ctx, apiKey.ID, id, OpenAIFilePassthroughRecord{AccountID: 1, UpstreamFileID: upstream, GroupID: filePassthroughTestGroup, UpstreamFP: fp}, time.Hour))
		return id
	}
	n1 := put(newAcc, "file-sub2-111111111111111111111111")
	o := put(oldAcc, "file-sub2-222222222222222222222222")
	n2 := put(newAcc, "file-sub2-333333333333333333333333")
	none := func(string) bool { return false }
	for _, order := range [][]string{{n1, o, n2}, {o, n1}, {n1, o}} {
		require.Equal(t, http.StatusNotFound, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, order, none).Status)
	}
	require.True(t, svc.ResolveOpenAIFilePassthroughRefs(ctx, apiKey, []string{n1, n2}, none).Pinned)
}

func TestOpenAIFilePinUnavailableReplyDefaults503(t *testing.T) {
	owner := newFilePassthroughTestAccount(1, 0, "https://x.example", "k", true)
	svc, _, _ := newFilePassthroughTestService([]Account{owner})
	fp, _ := svc.OpenAIFilePassthroughFingerprint(&owner)
	gid := filePassthroughTestGroup
	ctx := svc.WithOpenAIFilePassthroughPin(context.Background(), &gid, owner.ID, fp)
	status, _, _ := svc.OpenAIFilePinUnavailableReply(ctx, "gpt-5.4", "")
	require.Equal(t, http.StatusServiceUnavailable, status, "an otherwise healthy account rejected by channel/profit rules is not a rate limit")
}

func TestUploadOpenAIFilePassthrough_EarlyUpstreamResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusRequestEntityTooLarge) // 不读请求体就回
	}))
	defer srv.Close()
	svc, _, _ := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, srv.URL, "k", true)})
	pr, pw := io.Pipe()
	go func() {
		chunk := make([]byte, 32<<10)
		for i := 0; i < 64; i++ {
			if _, err := pw.Write(chunk); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
		_ = pw.Close()
	}()
	status, _, handled := svc.UploadOpenAIFilePassthrough(context.Background(), filePassthroughTestAPIKey(), "", pr, "multipart/form-data; boundary=b", -1, "")
	_ = pr.Close()
	require.True(t, handled)
	require.Equal(t, http.StatusRequestEntityTooLarge, status)
}

func TestOpenAIFilePassthroughLimitReaderNeverPassesLimit(t *testing.T) {
	for _, size := range []int{100, 101, 5000} {
		r := &openAIFilePassthroughLimitReader{r: strings.NewReader(strings.Repeat("x", size)), limit: 100}
		var sink strings.Builder
		_, err := io.CopyBuffer(&sink, r, make([]byte, 4096))
		require.LessOrEqual(t, sink.Len(), 100, "size %d", size)
		if size > 100 {
			require.ErrorIs(t, err, errOpenAIFilePassthroughTooLarge)
		} else {
			require.NoError(t, err)
		}
	}
}

func TestDeleteOpenAIFilePassthrough_RedirectIsFailure(t *testing.T) {
	for _, final := range []int{http.StatusOK, http.StatusNotFound} {
		landing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(final) }))
		redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, landing.URL+"/login", http.StatusFound)
		}))
		ctx := context.Background()
		apiKey := filePassthroughTestAPIKey()
		acc := newFilePassthroughTestAccount(1, 0, redir.URL, "k", true)
		svc, _, _ := newFilePassthroughTestService([]Account{acc})
		svc.httpUpstream = redirectAwareUpstream{}
		fp, _ := svc.OpenAIFilePassthroughFingerprint(&acc)
		id, _ := NewOpenAIFilePassthroughID()
		require.NoError(t, svc.openAIFilePassthroughStore().Put(ctx, apiKey.ID, id, OpenAIFilePassthroughRecord{AccountID: 1, UpstreamFileID: "file-sub2-0123456789abcdef01234567", GroupID: filePassthroughTestGroup, UpstreamFP: fp}, time.Hour))
		status, _, _ := svc.DeleteOpenAIFilePassthrough(ctx, apiKey, id)
		require.Equal(t, http.StatusBadGateway, status, "a redirect is not a deletion (landing %d)", final)
		rec, _ := svc.openAIFilePassthroughStore().Get(ctx, apiKey.ID, id)
		require.NotNil(t, rec, "the record is kept for a retry")
		redir.Close()
		landing.Close()
	}
}

// redirectAwareUpstream 按 ctx 上的禁止重定向标记决定是否跟随，与生产 HTTPUpstream 一致。
type redirectAwareUpstream struct{ HTTPUpstream }

func (redirectAwareUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	client := &http.Client{}
	if HTTPUpstreamRedirectsDisabled(req.Context()) {
		client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	return client.Do(req)
}

// earlySuccessUpstream 不读请求体，直接回带合法 id 的 200（模拟 Transport 在体未发完时拿到响应）。
type earlySuccessUpstream struct {
	HTTPUpstream
	deletes int
}

func (u *earlySuccessUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	if req.Method == http.MethodDelete {
		u.deletes++
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"file-sub2-0123456789abcdef01234567","object":"file"}`))}, nil
}

func TestUploadOpenAIFilePassthrough_EarlySuccessBeforeBodyCompletes(t *testing.T) {
	svc, _, _ := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, "https://x.example", "k", true)})
	up := &earlySuccessUpstream{}
	svc.httpUpstream = up
	apiKey := filePassthroughTestAPIKey()

	status, _, handled := svc.UploadOpenAIFilePassthrough(context.Background(), apiKey, "", strings.NewReader("--b\r\npartial"), "multipart/form-data; boundary=b", 100, "")
	require.True(t, handled)
	require.Equal(t, http.StatusBadGateway, status, "a success before the body finished is not registered")
	require.Equal(t, 1, up.deletes, "the upstream file is cleaned up")

	full := "--b\r\nfull\r\n--b--\r\n"
	r := strings.NewReader(full)
	status, _, _ = svc.UploadOpenAIFilePassthrough(context.Background(), apiKey, "", r, "multipart/form-data; boundary=b", int64(len(full)), "")
	require.Equal(t, http.StatusBadGateway, status, "the stub did not read the body, so it is still incomplete")
}

func TestUploadOpenAIFilePassthrough_GatewayBodyLimitIs413(t *testing.T) {
	for _, contentLength := range []int64{5000, -1} {
		x := &fakeXiong{files: map[string]string{}}
		srv := httptest.NewServer(x.handler(t))
		svc, _, _ := newFilePassthroughTestService([]Account{newFilePassthroughTestAccount(1, 0, srv.URL, "k", true)})
		svc.httpUpstream = redirectAwareUpstream{}
		// 与 RequestBodyLimit 中间件相同：网关上限小于本层 33MiB。
		body := http.MaxBytesReader(nil, io.NopCloser(strings.NewReader(strings.Repeat("x", 5000))), 1000)
		status, _, handled := svc.UploadOpenAIFilePassthrough(context.Background(), filePassthroughTestAPIKey(), "", body, "multipart/form-data; boundary=b", contentLength, "")
		require.True(t, handled)
		require.Equal(t, http.StatusRequestEntityTooLarge, status, "content-length %d", contentLength)
		srv.Close()
	}
}

func TestOpenAIFilePassthroughNetworkErrorLogsDropURLQuery(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	dead := httptest.NewServer(http.NotFoundHandler())
	base := dead.URL + "/?sig=SECRETQ"
	dead.Close()
	ctx := context.Background()
	apiKey := filePassthroughTestAPIKey()
	acc := newFilePassthroughTestAccount(1, 0, base, "k", true)
	svc, _, _ := newFilePassthroughTestService([]Account{acc})
	svc.httpUpstream = redirectAwareUpstream{}

	status, _, _ := uploadTestVideo(t, svc, apiKey)
	require.Equal(t, http.StatusBadGateway, status)
	fp, _ := svc.OpenAIFilePassthroughFingerprint(&acc)
	id, _ := NewOpenAIFilePassthroughID()
	require.NoError(t, svc.openAIFilePassthroughStore().Put(ctx, apiKey.ID, id, OpenAIFilePassthroughRecord{AccountID: 1, UpstreamFileID: "file-sub2-0123456789abcdef01234567", GroupID: filePassthroughTestGroup, UpstreamFP: fp}, time.Hour))
	status, _, _ = svc.DeleteOpenAIFilePassthrough(ctx, apiKey, id)
	require.Equal(t, http.StatusBadGateway, status)

	logs := buf.String()
	require.Contains(t, logs, "upload_failed")
	require.Contains(t, logs, "delete_failed")
	require.NotContains(t, logs, "SECRETQ")
	require.NotContains(t, logs, "/v1/files", "no request URL")

	raw := &url.Error{Op: "Post", URL: "https://u:p@h/v1/files?sig=SECRETQ", Err: errors.New("dial tcp: refused")}
	require.Contains(t, raw.Error(), "SECRETQ")
	require.Equal(t, "Post: dial tcp: refused", openAIFilePassthroughLogErr(fmt.Errorf("wrap: %w", raw)))
}
