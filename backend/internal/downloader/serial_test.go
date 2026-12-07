package downloader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/ratelimit"
)

// serialEngine 返回一个串行下载引擎与对应平台限速器。
func serialEngine(t *testing.T) (*Engine, *ratelimit.PlatformLimiter) {
	t.Helper()
	engine, _ := newDownloadEngine(t)
	engine.limiters = ratelimit.NewRegistry(config.RateLimitConfig{MaxConcurrent: 4, MaxConnections: 4}, 0.3)
	return engine, engine.limiters.Get("pypi")
}

func serialOptions(rawURL string) Options {
	return Options{
		URL:        rawURL,
		CacheKey:   cache.KeyFromURL(rawURL),
		Kind:       "package",
		TTLSeconds: 600,
		Platform:   "pypi",
	}
}

type serialResponse struct {
	status int
	header http.Header
	body   io.ReadCloser
	length int64
}

func serialTransport(resp serialResponse) fixedTransport {
	return fixedTransport(func(r *http.Request) (*http.Response, error) {
		h := resp.header
		if h == nil {
			h = make(http.Header)
		}
		return &http.Response{
			StatusCode:    resp.status,
			Header:        h,
			Body:          resp.body,
			ContentLength: resp.length,
			Request:       r,
		}, nil
	})
}

func TestDownloadSerialFullStream(t *testing.T) {
	engine, pl := serialEngine(t)
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		body:   io.NopCloser(bytes.NewReader([]byte("hello-serial"))),
	})}
	opt := serialOptions("https://mirror.test/serial/full.bin")

	res, err := engine.downloadSerial(context.Background(), pl, opt, nil, "", "serial")
	if err != nil {
		t.Fatal(err)
	}
	if res.Size != 12 || res.Strategy != "serial" || res.ContentType != "application/octet-stream" {
		t.Fatalf("res = %+v", res)
	}
	ent, data, ok := engine.cache.ReadAll(opt.CacheKey)
	if !ok || string(data) != "hello-serial" {
		t.Fatalf("cached ok=%v data=%q", ok, data)
	}
	if ent.SourceURL != opt.URL {
		t.Fatalf("source = %q", ent.SourceURL)
	}
}

func TestDownloadSerialPartialWithoutRangeIsRejected(t *testing.T) {
	engine, pl := serialEngine(t)
	h := http.Header{"Content-Range": {"bytes 0-4/10"}}
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusPartialContent,
		header: h,
		body:   io.NopCloser(bytes.NewReader([]byte("hello"))),
		length: 5,
	})}
	_, err := engine.downloadSerial(context.Background(), pl, serialOptions("https://mirror.test/serial/partial.bin"), nil, "", "serial")
	if err == nil || !strings.Contains(err.Error(), "partial content") {
		t.Fatalf("err = %v", err)
	}
}

func TestDownloadSerialResumesExistingTemp(t *testing.T) {
	engine, pl := serialEngine(t)
	opt := serialOptions("https://mirror.test/serial/resume.bin")
	tmp := engine.cache.TempPath(opt.CacheKey + ".serial")
	if err := os.WriteFile(tmp, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	var gotRange string
	tr := fixedTransport(func(r *http.Request) (*http.Response, error) {
		gotRange = r.Header.Get("Range")
		h := http.Header{"Content-Range": {"bytes 5-9/10"}}
		return &http.Response{
			StatusCode:    http.StatusPartialContent,
			Header:        h,
			Body:          io.NopCloser(bytes.NewReader([]byte("-world"))),
			ContentLength: 6,
			Request:       r,
		}, nil
	})
	engine.client = &http.Client{Transport: tr}

	res, err := engine.downloadSerial(context.Background(), pl, opt, nil, "", "serial")
	if err != nil {
		t.Fatal(err)
	}
	if gotRange != "bytes=5-" || res.Size != 11 {
		t.Fatalf("range=%q size=%d", gotRange, res.Size)
	}
	_, data, ok := engine.cache.ReadAll(opt.CacheKey)
	if !ok || string(data) != "hello-world" {
		t.Fatalf("data = %q", data)
	}
}

func TestDownloadSerialRestartsWhenUpstreamIgnoresRange(t *testing.T) {
	engine, pl := serialEngine(t)
	opt := serialOptions("https://mirror.test/serial/restart.bin")
	tmp := engine.cache.TempPath(opt.CacheKey + ".serial")
	if err := os.WriteFile(tmp, []byte("stale-prefix"), 0o644); err != nil {
		t.Fatal(err)
	}
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		body:   io.NopCloser(bytes.NewReader([]byte("fresh"))),
	})}
	res, err := engine.downloadSerial(context.Background(), pl, opt, nil, "", "serial")
	if err != nil {
		t.Fatal(err)
	}
	if res.Size != 5 {
		t.Fatalf("size = %d", res.Size)
	}
	_, data, _ := engine.cache.ReadAll(opt.CacheKey)
	if string(data) != "fresh" {
		t.Fatalf("data = %q", data)
	}
}

func TestDownloadSerialRejectsHTMLAndDockerJSON(t *testing.T) {
	engine, pl := serialEngine(t)
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		header: http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		body:   io.NopCloser(bytes.NewReader([]byte("<html>"))),
	})}
	if _, err := engine.downloadSerial(context.Background(), pl, serialOptions("https://mirror.test/serial/a.whl"), nil, "", "serial"); err == nil || !strings.Contains(err.Error(), "HTML") {
		t.Fatalf("html err = %v", err)
	}

	engine2, pl2 := serialEngine(t)
	engine2.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		header: http.Header{"Content-Type": {"application/vnd.docker.distribution.manifest.v2+json"}},
		body:   io.NopCloser(bytes.NewReader([]byte(`{"manifest":1}`))),
	})}
	dockerOpt := serialOptions("https://mirror.test/v2/library/ubuntu/blobs/sha256:abc")
	dockerOpt.Platform = "docker"
	pl2 = engine2.limiters.Get("docker")
	if _, err := engine2.downloadSerial(context.Background(), pl2, dockerOpt, nil, "", "serial"); err == nil || !strings.Contains(err.Error(), "docker") {
		t.Fatalf("docker err = %v", err)
	}
}

func TestDownloadSerialRejectsETagChange(t *testing.T) {
	engine, pl := serialEngine(t)
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		header: http.Header{"Etag": {`"new"`}},
		body:   io.NopCloser(bytes.NewReader([]byte("x"))),
	})}
	opt := serialOptions("https://mirror.test/serial/etag.bin")
	opt.IdentityETag = `"old"`
	_, err := engine.downloadSerial(context.Background(), pl, opt, nil, "", "serial")
	if err == nil || ClassOf(err) != ClassContentChanged {
		t.Fatalf("err = %v class=%v", err, ClassOf(err))
	}
}

func TestDownloadSerialSizeMismatches(t *testing.T) {
	engine, pl := serialEngine(t)
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		header: http.Header{"Content-Range": {"bytes 0-4/10"}},
		body:   io.NopCloser(bytes.NewReader([]byte("hello"))),
		length: 5,
	})}
	opt := serialOptions("https://mirror.test/serial/size.bin")
	opt.HasKnownSize = true
	opt.KnownSize = 20
	_, err := engine.downloadSerial(context.Background(), pl, opt, nil, "", "serial")
	if err == nil || !strings.Contains(err.Error(), "content-range total mismatch") {
		t.Fatalf("content-range err = %v", err)
	}

	engine2, pl2 := serialEngine(t)
	engine2.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		body:   io.NopCloser(bytes.NewReader([]byte("hello"))),
		length: 5,
	})}
	opt2 := serialOptions("https://mirror.test/serial/size2.bin")
	opt2.HasKnownSize = true
	opt2.KnownSize = 10
	_, err = engine2.downloadSerial(context.Background(), pl2, opt2, nil, "", "serial")
	if err == nil || !strings.Contains(err.Error(), "upstream size mismatch") {
		t.Fatalf("size err = %v", err)
	}
}

func TestDownloadSerialDigestMismatch(t *testing.T) {
	engine, pl := serialEngine(t)
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		body:   io.NopCloser(bytes.NewReader([]byte("payload"))),
	})}
	opt := serialOptions("https://mirror.test/serial/digest.bin")
	sum := sha256.Sum256([]byte("other"))
	opt.ExpectedSHA256 = fmt.Sprintf("%x", sum)
	_, err := engine.downloadSerial(context.Background(), pl, opt, nil, "", "serial")
	if err == nil || ClassOf(err) != ClassContentChanged {
		t.Fatalf("err = %v class=%v", err, ClassOf(err))
	}
}

func TestDownloadSerialUpstreamStatus(t *testing.T) {
	engine, pl := serialEngine(t)
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusNotFound,
		body:   io.NopCloser(strings.NewReader("nope")),
	})}
	_, err := engine.downloadSerial(context.Background(), pl, serialOptions("https://mirror.test/serial/404.bin"), nil, "", "serial")
	if err == nil {
		t.Fatal("expected status error")
	}
}

func TestDownloadSerialMatchedDigestSucceeds(t *testing.T) {
	engine, pl := serialEngine(t)
	body := []byte("verified-payload")
	engine.client = &http.Client{Transport: serialTransport(serialResponse{
		status: http.StatusOK,
		body:   io.NopCloser(bytes.NewReader(body)),
	})}
	opt := serialOptions("https://mirror.test/serial/verified.bin")
	sum := sha256.Sum256(body)
	opt.ExpectedSHA256 = fmt.Sprintf("%x", sum)
	res, err := engine.downloadSerial(context.Background(), pl, opt, nil, "", "serial")
	if err != nil {
		t.Fatal(err)
	}
	if res.Entry.Digest != opt.ExpectedSHA256 {
		t.Fatalf("entry = %+v", res.Entry)
	}
}

// 串行下载同样要接受请求取消，且不留下半成品元数据。
func TestDownloadSerialHonorsCancellation(t *testing.T) {
	engine, pl := serialEngine(t)
	ctx, cancel := context.WithCancel(context.Background())
	engine.client = &http.Client{Transport: fixedTransport(func(r *http.Request) (*http.Response, error) {
		cancel()
		return nil, context.Canceled
	})}
	opt := serialOptions("https://mirror.test/serial/cancel.bin")
	if _, err := engine.downloadSerial(ctx, pl, opt, nil, "", "serial"); err == nil {
		t.Fatal("expected cancellation error")
	}
	if _, _, ok := engine.cache.ReadAll(opt.CacheKey); ok {
		t.Fatal("cancelled download must not be cached")
	}
}
