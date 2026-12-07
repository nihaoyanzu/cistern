package downloader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

type integrityRoundTripFunc func(*http.Request) (*http.Response, error)

func (f integrityRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPyPIDigestMismatchRetriesVerifiedFallback(t *testing.T) {
	correct := []byte("verified package bytes")
	wrong := []byte(strings.Repeat("x", len(correct)))
	wantSum := sha256.Sum256(correct)
	want := hex.EncodeToString(wantSum[:])
	var mirrorGets, officialGets atomic.Int32
	transport := integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "official.test" && (r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "") {
			t.Errorf("mirror credentials were forwarded to fallback: %v", r.Header)
		}
		body := correct
		count := &officialGets
		if r.URL.Host == "mirror.test" {
			body = wrong
			count = &mirrorGets
		}
		h := make(http.Header)
		h.Set("Content-Length", fmt.Sprint(len(body)))
		h.Set("ETag", `"stable"`)
		status := http.StatusOK
		data := []byte(nil)
		if r.Method == http.MethodGet {
			count.Add(1)
			status = http.StatusPartialContent
			h.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(body)-1, len(body)))
			data = body
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(body)), Request: r}, nil
	})

	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	engine := New(manager, ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 4, MaxConnections: 4}, 0.3), "", nil, nil, nil)
	engine.client.Transport = transport
	engine.headClient.Transport = transport
	url := "https://mirror.test/packages/wheel.whl"
	result, err := engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: cache.KeyFromURL(url), Platform: "pypi", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(correct)), ChunkSize: int64(len(correct)), Concurrency: 1,
		ExpectedSHA256: want, IntegrityFallbackURL: "https://official.test/packages/wheel.whl",
		Headers: http.Header{"Authorization": {"mirror-secret"}, "Cookie": {"session=mirror"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if mirrorGets.Load() != 1 || officialGets.Load() != 1 {
		t.Fatalf("requests: mirror=%d official=%d", mirrorGets.Load(), officialGets.Load())
	}
	data, err := os.ReadFile(result.Entry.FilePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(correct) || result.Entry.Digest != want {
		t.Fatalf("cached invalid package: data=%q digest=%q", data, result.Entry.Digest)
	}
}

func TestPyPIFallbackURLUsesPackagePath(t *testing.T) {
	opt := Options{
		Platform: "pypi", SourceURL: "https://mirrors.aliyun.com/pypi/packages/ab/cd/wheel.whl",
		ExpectedSHA256: strings.Repeat("a", 64),
	}
	if got := integrityFallbackURL(opt); got != "https://files.pythonhosted.org/packages/ab/cd/wheel.whl" {
		t.Fatalf("fallback = %q", got)
	}
}

func TestPyPIFallbackMismatchDoesNotCache(t *testing.T) {
	wrong := []byte("wrong")
	wantSum := sha256.Sum256([]byte("right"))
	want := hex.EncodeToString(wantSum[:])
	transport := integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		h.Set("Content-Length", fmt.Sprint(len(wrong)))
		h.Set("ETag", `"stable"`)
		status := http.StatusOK
		data := []byte(nil)
		if r.Method == http.MethodGet {
			status = http.StatusPartialContent
			h.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(wrong)-1, len(wrong)))
			data = wrong
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(wrong)), Request: r}, nil
	})
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	engine := New(manager, ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 4, MaxConnections: 4}, 0.3), "", nil, nil, nil)
	engine.client.Transport = transport
	engine.headClient.Transport = transport
	url := "https://mirror.test/packages/wheel.whl"
	key := cache.KeyFromURL(url)
	_, err = engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "pypi", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(wrong)), ChunkSize: int64(len(wrong)), Concurrency: 1,
		ExpectedSHA256: want, IntegrityFallbackURL: "https://official.test/packages/wheel.whl",
	})
	if err == nil || ErrorCode(err) != CodeDigestMismatch {
		t.Fatalf("expected digest mismatch, got %v", err)
	}
	if _, ok := manager.Get(key); ok {
		t.Fatal("cached an artifact rejected by both sources")
	}
}

func TestPyPIStreamRetryUsesOfficialAfterDigestMismatch(t *testing.T) {
	correct := []byte("verified package bytes")
	wrong := []byte(strings.Repeat("x", len(correct)))
	wantSum := sha256.Sum256(correct)
	want := hex.EncodeToString(wantSum[:])
	var mirrorGets, officialGets atomic.Int32
	transport := integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := correct
		count := &officialGets
		if r.URL.Host == "mirror.test" {
			body = wrong
			count = &mirrorGets
		}
		count.Add(1)
		h := make(http.Header)
		h.Set("Content-Length", fmt.Sprint(len(body)))
		h.Set("ETag", `"stable"`)
		return &http.Response{StatusCode: http.StatusOK, Header: h, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	})
	manager, err := cache.New(t.TempDir(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	engine := New(manager, ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 4, MaxConnections: 4}, 0.3), "", nil, nil, nil)
	engine.client.Transport = transport
	url := "https://mirror.test/packages/wheel.whl"
	opt := Options{
		URL: url, SourceURL: url, CacheKey: cache.KeyFromURL(url), Platform: "pypi", Kind: "package",
		HasKnownSize: true, KnownSize: int64(len(correct)), ExpectedSHA256: want,
		IntegrityFallbackURL: "https://official.test/packages/wheel.whl",
	}
	first := httptest.NewRecorder()
	_, err = engine.ServePackage(context.Background(), first, opt)
	if ErrorCode(err) != CodeDigestMismatch {
		t.Fatalf("first request error = %v", err)
	}
	if _, ok := manager.Get(opt.CacheKey); ok {
		t.Fatal("cached corrupt first response")
	}
	second := httptest.NewRecorder()
	_, err = engine.ServePackage(context.Background(), second, opt)
	if err != nil || second.Body.String() != string(correct) {
		t.Fatalf("retry result: body=%q err=%v", second.Body.String(), err)
	}
	if mirrorGets.Load() != 1 || officialGets.Load() != 1 {
		t.Fatalf("requests: mirror=%d official=%d", mirrorGets.Load(), officialGets.Load())
	}
}
