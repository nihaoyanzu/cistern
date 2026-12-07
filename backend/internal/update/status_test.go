package update

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"go.uber.org/zap"

	"github.com/nihaoyanzu/cistern/internal/version"
)

type ghReleaseFixture struct {
	TagName string    `json:"tag_name"`
	HTMLURL string    `json:"html_url"`
	Assets  []ghAsset `json:"assets"`
}

func newUpdateServer(t *testing.T, status int, body []byte, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		if !strings.HasSuffix(r.URL.Path, "/releases/latest") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestStatusFetchesLatestRelease(t *testing.T) {
	var hits atomic.Int32
	asset := assetPrefix + runtime.GOOS + "_" + runtime.GOARCH
	body, err := json.Marshal(ghReleaseFixture{
		TagName: "v99.0.0",
		HTMLURL: "https://github.test/release",
		Assets: []ghAsset{
			{Name: "unrelated", BrowserDownloadURL: "https://x/unrelated"},
			{Name: asset, BrowserDownloadURL: "https://x/" + asset, Size: 42},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := newUpdateServer(t, http.StatusOK, body, &hits)
	c := New(nil, zap.NewNop())
	c.apiBase = srv.URL

	st := c.Status(context.Background(), true)
	if st.Error != "" {
		t.Fatalf("error = %q", st.Error)
	}
	if st.Latest != "99.0.0" {
		t.Fatalf("latest = %q", st.Latest)
	}
	if !st.UpdateAvailable {
		t.Fatalf("update not detected: %+v", st)
	}
	if st.AssetName != asset {
		t.Fatalf("asset = %q, want %q", st.AssetName, asset)
	}
	if st.ReleaseURL != "https://github.test/release" {
		t.Fatalf("release url = %q", st.ReleaseURL)
	}
	if st.Current != normalizeVersion(version.Version) {
		t.Fatalf("current = %q", st.Current)
	}
	if st.CheckedAt.IsZero() {
		t.Fatal("checked_at missing")
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d", hits.Load())
	}

	// 非 force：命中短缓存，不再打上游
	_ = c.Status(context.Background(), false)
	if hits.Load() != 1 {
		t.Fatalf("cache miss: hits = %d", hits.Load())
	}
	// force：重新请求
	_ = c.Status(context.Background(), true)
	if hits.Load() != 2 {
		t.Fatalf("force did not refresh: hits = %d", hits.Load())
	}
}

func TestStatusSameVersionNoUpdate(t *testing.T) {
	body, _ := json.Marshal(ghReleaseFixture{TagName: "v" + normalizeVersion(version.Version)})
	srv := newUpdateServer(t, http.StatusOK, body, nil)
	c := New(nil, zap.NewNop())
	c.apiBase = srv.URL
	st := c.Status(context.Background(), true)
	if st.Error != "" || st.UpdateAvailable {
		t.Fatalf("status = %+v", st)
	}
}

func TestStatusUpstreamErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"http 500", http.StatusInternalServerError, "boom", "GitHub API 500"},
		{"rate limited", http.StatusForbidden, "rate limit exceeded", "GitHub API 403"},
		{"invalid json", http.StatusOK, `{"tag_name":`, "解析 Release 失败"},
		{"missing tag", http.StatusOK, `{"html_url":"x"}`, "Release 无 tag_name"},
	}
	for _, cse := range cases {
		t.Run(cse.name, func(t *testing.T) {
			srv := newUpdateServer(t, cse.status, []byte(cse.body), nil)
			c := New(nil, zap.NewNop())
			c.apiBase = srv.URL
			st := c.Status(context.Background(), true)
			if st.Error == "" || !strings.Contains(st.Error, cse.want) {
				t.Fatalf("error = %q, want contain %q", st.Error, cse.want)
			}
			if st.UpdateAvailable {
				t.Fatal("error status reported update")
			}
		})
	}
}

func TestStatusUnreachableUpstream(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	c := New(nil, zap.NewNop())
	c.apiBase = url
	st := c.Status(context.Background(), true)
	if st.Error == "" || !strings.Contains(st.Error, "无法访问 GitHub") {
		t.Fatalf("error = %q", st.Error)
	}
}

func TestStatusCancelledContext(t *testing.T) {
	var hits atomic.Int32
	srv := newUpdateServer(t, http.StatusOK, []byte(`{"tag_name":"v1.0.0"}`), &hits)
	c := New(nil, zap.NewNop())
	c.apiBase = srv.URL
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	st := c.Status(ctx, true)
	if st.Error == "" {
		t.Fatal("cancelled status reported success")
	}
}

func TestPickerHelpers(t *testing.T) {
	platformAsset := assetPrefix + runtime.GOOS + "_" + runtime.GOARCH
	assets := []ghAsset{
		{Name: "SHA256SUMS"},
		{Name: platformAsset},
		{Name: platformAsset + ".sha256sums"},
	}
	if got := pickAsset(assets); got == nil || !strings.HasPrefix(got.Name, assetPrefix+runtime.GOOS) {
		t.Fatalf("pickAsset = %+v", got)
	}
	if got := pickAsset([]ghAsset{{Name: "other"}}); got != nil {
		t.Fatalf("pickAsset matched %+v", got)
	}
	if got := pickChecksums(assets); got == nil || got.Name != "SHA256SUMS" {
		t.Fatalf("pickChecksums = %+v", got)
	}
	if got := pickChecksums([]ghAsset{{Name: "other"}}); got != nil {
		t.Fatalf("pickChecksums matched %+v", got)
	}
}
