package huggingface

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/downloader"
)

func TestTextDetection(t *testing.T) {
	p := &HuggingFacePlatform{}
	if p.TextDetectPriority() != 80 {
		t.Fatalf("priority = %d", p.TextDetectPriority())
	}
	text := "owner/repo\n# comment\ndatasets/o/d@dev:data/train.csv\n"
	if !p.LookLikePrefetchText(text) {
		t.Fatal("repo list not recognised")
	}
	res, ok := p.ParsePrefetchText(text)
	if !ok || res.Kind != "hf_repo" || len(res.Items) != 2 {
		t.Fatalf("result = %+v ok=%v", res, ok)
	}
	if res.Items[0] != "owner/repo" || res.Items[1] != "datasets/o/d@dev:data/train.csv" {
		t.Fatalf("items = %v", res.Items)
	}
	for name, text := range map[string]string{
		"empty":        "",
		"requirements": "requests==2.0\nflask>=2\n",
		"go mod":       "module x\nrequire github.com/a/b v1.0.0\n",
		"npm":          `{"name":"x","dependencies":{"react":"^18"}}`,
	} {
		if p.LookLikePrefetchText(text) {
			t.Errorf("%s recognised as hf", name)
		}
		if _, ok := p.ParsePrefetchText(text); ok {
			t.Errorf("%s parsed as hf", name)
		}
	}
}

func TestPrefetchOwnership(t *testing.T) {
	p := &HuggingFacePlatform{}
	for _, item := range []string{
		"owner/repo",
		"datasets/owner/data@dev:x.csv",
		"https://huggingface.co/owner/repo",
		"https://huggingface.co/owner/repo/resolve/main/model.bin",
		"https://huggingface.co/api/models/owner/repo",
	} {
		if !p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = false", item)
		}
	}
	for _, item := range []string{"", "lodash@4", "com.google.guava:guava:1", "rsc.io/quote@v1.0.0"} {
		if p.OwnsPrefetchItem(item) {
			t.Errorf("OwnsPrefetchItem(%q) = true", item)
		}
	}
	if p.PrefetchPriority() != 100 {
		t.Fatalf("prefetch priority = %d", p.PrefetchPriority())
	}
}

func TestCapabilities(t *testing.T) {
	p := &HuggingFacePlatform{}
	cfg := config.Config{Platforms: map[string]config.PlatformConfig{
		"huggingface": {UpstreamToken: " hf_token "},
	}}
	h := http.Header{}
	if err := p.InjectUpstreamAuth(context.Background(), h, cfg, "/owner/repo/resolve/main/x"); err != nil {
		t.Fatal(err)
	}
	if got := h.Get("Authorization"); got != "Bearer hf_token" {
		t.Fatalf("authorization = %q", got)
	}
	// 未配置 token 不写头
	h = http.Header{}
	if err := p.InjectUpstreamAuth(context.Background(), h, config.Config{}, ""); err != nil {
		t.Fatal(err)
	}
	if got := h.Get("Authorization"); got != "" {
		t.Fatalf("unexpected authorization = %q", got)
	}

	key, digest := p.PackageCacheIdentity("/x", "https://hf/owner/repo/resolve/main/a", http.Header{"X-Linked-Etag": {"abc"}}, "urlkey")
	if key != "hf:pkg:urlkey" || digest != "" {
		t.Fatalf("identity = %q %q", key, digest)
	}
	if got := p.DetectIndexContentType("application/json", "", nil); !strings.Contains(got, "json") {
		t.Fatalf("index ct = %q", got)
	}
	if got := p.DetectIndexContentType("", "", []byte(`[{"type":"file"}]`)); got == "" {
		t.Fatal("empty index ct")
	}
}

func TestRouteVariants(t *testing.T) {
	p := &HuggingFacePlatform{}
	cfg := config.PlatformConfig{
		Upstream:     "https://huggingface.co",
		FileUpstream: "https://cdn-lfs.huggingface.co",
	}
	for _, path := range []string{"/", "/spaces/o/r", "/api/spaces/o/r", "/o/r"} {
		if m := p.Route(path, cfg); m != nil {
			t.Errorf("Route(%q) = %+v", path, m)
		}
	}
	if m := p.Route("/owner/repo/resolve/main/model.bin", cfg); m == nil || m.Strategy != "parallel" {
		t.Fatalf("resolve route = %+v", m)
	}
	if m := p.Route("/api/models/owner/repo/tree/main", cfg); m == nil || !m.IsIndex {
		t.Fatalf("api route = %+v", m)
	}
	if m := p.Route("/owner/repo/resolve/main/model.bin", config.PlatformConfig{}); m != nil {
		t.Fatalf("missing upstream = %+v", m)
	}
}

func TestTransformIndex(t *testing.T) {
	p := &HuggingFacePlatform{}
	cfg := config.Config{
		Server: config.ServerConfig{PublicHost: "mirror.local"},
		Platforms: map[string]config.PlatformConfig{
			"huggingface": {Upstream: "https://huggingface.co", FileUpstream: "https://cdn-lfs.huggingface.co"},
		},
	}
	body := []byte(`[{"type":"file","path":"a.bin","size":1}]`)
	res := p.TransformIndex(body, "application/json", cfg, "", "https://huggingface.co/api/models/o/r/tree/main")
	if len(res.Body) == 0 || res.ETag == "" || res.ContentType == "" {
		t.Fatalf("result = %+v", res)
	}
}

func TestExpectedDigestFromHead(t *testing.T) {
	p := &HuggingFacePlatform{}
	blob := strings.Repeat("45", 20) // 40 位 git blob 对象 ID
	// 非 LFS 文件：ETag 即 git blob 对象 ID，用 git-sha1: 前缀区分于普通 sha1(内容)
	got := p.ExpectedDigestFromHead("/bert-base-uncased/resolve/main/config.json", `"`+blob+`"`)
	if got != "git-sha1:"+blob {
		t.Fatalf("digest = %q", got)
	}
	// 可变分支（main）不落摘要表：上游内容更新后旧摘要会误判
	if d := downloader.LookupDigest("https://hf.example/bert-base-uncased/resolve/main/config.json"); d != "" {
		t.Fatalf("mutable revision remembered: %q", d)
	}
	// 固定提交号可以长期记住
	pinned := "https://hf.example/bert-base-uncased/resolve/" + strings.Repeat("a1", 20) + "/config.json"
	if got := p.ExpectedDigestFromHead(pinned, blob); got != "git-sha1:"+blob {
		t.Fatalf("pinned digest = %q", got)
	}
	if d := downloader.LookupDigest(pinned); d != "git-sha1:"+blob {
		t.Fatalf("pinned revision not remembered: %q", d)
	}
	// 不是 git blob 形态 / 不是 resolve 路径 → 不猜
	if got := p.ExpectedDigestFromHead("/bert-base-uncased/resolve/main/config.json", `W/"abc"`); got != "" {
		t.Fatalf("weak etag accepted: %q", got)
	}
	if got := p.ExpectedDigestFromHead("/api/models/bert/tree/main", blob); got != "" {
		t.Fatalf("non file path accepted: %q", got)
	}
}
