package downloader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/cache"
)

func TestContentDigestClaim(t *testing.T) {
	cases := []struct {
		name   string
		header map[string]string
		want   string
	}{
		{
			name:   "hf linked etag quoted",
			header: map[string]string{"X-Linked-Etag": `"db3ccef727493272bd338ca87a3e186caaf5fe442118de1c561f7e07ac15a70e"`},
			want:   "db3ccef727493272bd338ca87a3e186caaf5fe442118de1c561f7e07ac15a70e",
		},
		{
			name:   "weak prefix and sha256 scheme",
			header: map[string]string{"X-Linked-Etag": `W/"sha256:DB3CCEF727493272BD338CA87A3E186CAAF5FE442118DE1C561F7E07AC15A70E"`},
			want:   "db3ccef727493272bd338ca87a3e186caaf5fe442118de1c561f7e07ac15a70e",
		},
		{
			name:   "git blob sha1 is not a content digest",
			header: map[string]string{"X-Linked-Etag": `"4f3e1e8b4e9d2f0a1c3b5d7e9f0a2c4e6b8d0f1a"`},
			want:   "",
		},
		{name: "missing", header: map[string]string{}, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			for k, v := range tc.header {
				h.Set(k, v)
			}
			if got := contentDigestClaim(h); got != tc.want {
				t.Fatalf("contentDigestClaim = %q, want %q", got, tc.want)
			}
		})
	}
}

// HF 只在 X-Linked-Etag 给出内容 sha256；下载时要按它校验，
// 入库后 Digest 与 UpstreamDigest 都记这份摘要，ETag 用强校验器。
func TestDownloadRecordsUpstreamContentDigest(t *testing.T) {
	engine, manager := newDownloadEngine(t)
	payload := bytes.Repeat([]byte("gguf"), 32*1024)
	sum := sha256.Sum256(payload)
	claim := hex.EncodeToString(sum[:])

	base := rangeTransport(payload, nil)
	engine.client.Transport = integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := base(r)
		if resp != nil {
			resp.Header.Set("X-Linked-Etag", `"`+claim+`"`)
		}
		return resp, err
	})
	engine.headClient.Transport = engine.client.Transport

	url := "https://hf-mirror.com/models/record-digest.gguf"
	key := cache.KeyFromURL(url)
	res, err := engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "huggingface", Kind: "package",
		ChunkSize: 64 * 1024, Concurrency: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Entry.UpstreamDigest != claim {
		t.Fatalf("UpstreamDigest = %q, want %q", res.Entry.UpstreamDigest, claim)
	}
	if res.Entry.Digest != claim {
		t.Fatalf("Digest = %q, want verified linked digest %q", res.Entry.Digest, claim)
	}
	if res.Entry.ETag != `"`+claim+`"` {
		t.Fatalf("ETag = %q, want strong claim", res.Entry.ETag)
	}
	stored, ok := manager.Get(key, "huggingface")
	if !ok || stored.UpstreamDigest != claim || stored.Digest != claim {
		t.Fatalf("stored entry lost upstream digest: %+v", stored)
	}
}

// 上游声明的 LFS oid 与正文不符时必须失败，不能把错误内容入库。
func TestDownloadRejectsWrongLinkedDigest(t *testing.T) {
	engine, _ := newDownloadEngine(t)
	payload := bytes.Repeat([]byte("gguf"), 32*1024)
	const wrong = "db3ccef727493272bd338ca87a3e186caaf5fe442118de1c561f7e07ac15a70e"

	base := rangeTransport(payload, nil)
	engine.client.Transport = integrityRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		resp, err := base(r)
		if resp != nil {
			resp.Header.Set("X-Linked-Etag", `"`+wrong+`"`)
		}
		return resp, err
	})
	engine.headClient.Transport = engine.client.Transport

	url := "https://hf-mirror.com/models/wrong-digest.gguf"
	_, err := engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: cache.KeyFromURL(url), Platform: "huggingface", Kind: "package",
		ChunkSize: 64 * 1024, Concurrency: 2,
	})
	if err == nil {
		t.Fatal("wrong linked digest was accepted")
	}
	if ErrorCode(err) != CodeDigestMismatch {
		t.Fatalf("error code = %v, want digest mismatch: %v", ErrorCode(err), err)
	}
}

// 上游没给内容摘要时，行为保持不变：弱 ETag + 空摘要。
func TestDownloadWithoutContentDigestKeepsWeakETag(t *testing.T) {
	engine, manager := newDownloadEngine(t)
	payload := bytes.Repeat([]byte("data"), 16*1024)
	engine.client.Transport = rangeTransport(payload, nil)
	engine.headClient.Transport = engine.client.Transport

	url := "https://example.test/no-digest.bin"
	key := cache.KeyFromURL(url)
	if _, err := engine.GetOrDownload(context.Background(), Options{
		URL: url, SourceURL: url, CacheKey: key, Platform: "pypi", Kind: "package",
		ChunkSize: 32 * 1024, Concurrency: 2,
	}); err != nil {
		t.Fatal(err)
	}
	entry, ok := manager.Get(key, "pypi")
	if !ok {
		t.Fatal("entry missing")
	}
	if entry.UpstreamDigest != "" {
		t.Fatalf("UpstreamDigest = %q, want empty", entry.UpstreamDigest)
	}
	if len(entry.ETag) < 3 || entry.ETag[:3] != `W/"` {
		t.Fatalf("ETag = %q, want weak validator", entry.ETag)
	}
}
