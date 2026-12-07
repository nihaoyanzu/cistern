package platform

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
	"github.com/nihaoyanzu/cistern/internal/router"
)

// ── 测试替身 ────────────────────────────────────────────────────

type fakePlatform struct {
	name  string
	route func(path string, cfg config.PlatformConfig) *router.Match
}

func (f *fakePlatform) Name() string { return f.name }
func (f *fakePlatform) Route(path string, cfg config.PlatformConfig) *router.Match {
	if f.route != nil {
		return f.route(path, cfg)
	}
	return nil
}
func (f *fakePlatform) TransformIndex(body []byte, _ string, _ config.Config, _, _ string) IndexResult {
	return IndexResult{Body: body}
}

type fakeExpander struct {
	fakePlatform
	prio  int
	owns  string
	order *[]string
}

func (f *fakeExpander) PrefetchPriority() int { return f.prio }
func (f *fakeExpander) OwnsPrefetchItem(item string) bool {
	return item == f.owns
}
func (f *fakeExpander) ExpandPrefetchItem(PrefetchExpandEnv, string) ([]string, error) {
	return nil, nil
}

type fakeDetector struct {
	fakePlatform
	prio int
}

func (f *fakeDetector) TextDetectPriority() int          { return f.prio }
func (f *fakeDetector) LookLikePrefetchText(string) bool { return true }
func (f *fakeDetector) ParsePrefetchText(string) (TextDetectResult, bool) {
	return TextDetectResult{}, true
}

func withPlatforms(t *testing.T, ps ...Platform) {
	t.Helper()
	mu.Lock()
	saved := platforms
	platforms = append([]Platform{}, ps...)
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		platforms = saved
		mu.Unlock()
	})
}

// ── 注册表 ──────────────────────────────────────────────────────

func TestAllAndByName(t *testing.T) {
	a := &fakePlatform{name: "alpha"}
	b := &fakePlatform{name: "beta"}
	withPlatforms(t, a, b)

	if got := All(); len(got) != 2 || got[0].Name() != "alpha" || got[1].Name() != "beta" {
		t.Fatalf("All = %v", got)
	}
	// 返回的切片是副本：调用方修改不能影响注册表
	all := All()
	all[0] = nil
	if All()[0] == nil {
		t.Fatal("All exposed internal slice")
	}
	if ByName("beta") != b {
		t.Fatal("ByName(beta) mismatch")
	}
	if ByName("missing") != nil {
		t.Fatal("ByName(missing) should be nil")
	}
}

func TestRegisterAppends(t *testing.T) {
	withPlatforms(t)
	p := &fakePlatform{name: "delta"}
	Register(p)
	if ByName("delta") != p {
		t.Fatal("Register did not add platform")
	}
}

func TestMatchSkipsDisabledAndFallsThrough(t *testing.T) {
	order := []string{}
	first := &fakePlatform{name: "first", route: func(string, config.PlatformConfig) *router.Match {
		order = append(order, "first")
		return nil
	}}
	second := &fakePlatform{name: "second", route: func(path string, _ config.PlatformConfig) *router.Match {
		order = append(order, "second")
		return &router.Match{Platform: "second", TargetURL: "https://up" + path}
	}}
	withPlatforms(t, first, second)

	cfg := config.Config{Platforms: map[string]config.PlatformConfig{
		"first":  {Enabled: false},
		"second": {Enabled: true},
	}}
	m := Match("/pkg", cfg)
	if m == nil || m.Platform != second || m.Match.Platform != "second" {
		t.Fatalf("Match = %+v", m)
	}
	if len(order) != 1 || order[0] != "second" {
		t.Fatalf("disabled platform was consulted: %v", order)
	}

	// 平台已注册但配置缺失 → 视为未启用
	cfg.Platforms = map[string]config.PlatformConfig{}
	if Match("/pkg", cfg) != nil {
		t.Fatal("unconfigured platform matched")
	}
}

func TestPrefetchExpandersOrderedByPriority(t *testing.T) {
	low := &fakeExpander{fakePlatform: fakePlatform{name: "low"}, prio: 1}
	high := &fakeExpander{fakePlatform: fakePlatform{name: "high"}, prio: 9}
	mid1 := &fakeExpander{fakePlatform: fakePlatform{name: "mid1"}, prio: 5}
	mid2 := &fakeExpander{fakePlatform: fakePlatform{name: "mid2"}, prio: 5}
	plain := &fakePlatform{name: "plain"}
	withPlatforms(t, low, high, plain, mid1, mid2)

	got := PrefetchExpanders()
	names := make([]string, len(got))
	for i, e := range got {
		names[i] = e.(*fakeExpander).name
	}
	// 同优先级保持注册顺序（稳定排序）
	want := []string{"high", "mid1", "mid2", "low"}
	if len(names) != len(want) {
		t.Fatalf("expanders = %v", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("expanders = %v, want %v", names, want)
		}
	}
	if len(got) != 4 {
		t.Fatalf("non-expander platform included: %d", len(got))
	}
}

func TestLookupPrefetchOwner(t *testing.T) {
	low := &fakeExpander{fakePlatform: fakePlatform{name: "low"}, prio: 1, owns: "shared"}
	high := &fakeExpander{fakePlatform: fakePlatform{name: "high"}, prio: 9, owns: "shared"}
	withPlatforms(t, low, high)

	if got := LookupPrefetchOwner("shared"); got == nil || got.Name() != "high" {
		t.Fatalf("owner = %v, want highest priority", got)
	}
	if LookupPrefetchOwner("nobody") != nil {
		t.Fatal("unowned item returned an owner")
	}
}

func TestTextDetectorsOrdered(t *testing.T) {
	d1 := &fakeDetector{fakePlatform: fakePlatform{name: "d1"}, prio: 2}
	d2 := &fakeDetector{fakePlatform: fakePlatform{name: "d2"}, prio: 7}
	withPlatforms(t, d1, d2, &fakePlatform{name: "plain"})
	got := TextDetectors()
	if len(got) != 2 {
		t.Fatalf("detectors = %d", len(got))
	}
	if got[0].(*fakeDetector).name != "d2" || got[1].(*fakeDetector).name != "d1" {
		t.Fatalf("detector order = %v", got)
	}
}

// ── 头过滤 ──────────────────────────────────────────────────────

func TestFilterRequestHeadersDropsHopByHop(t *testing.T) {
	h := http.Header{}
	for _, k := range []string{
		"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
	} {
		h.Set(k, "x")
	}
	h.Set("Accept", "application/json")
	h.Set("Accept-Encoding", "gzip")
	h.Set("Cookie", "a=b")

	out := FilterRequestHeaders(h)
	for k := range h {
		switch k {
		case "Accept", "Accept-Encoding", "Cookie":
			if out.Get(k) == "" {
				t.Fatalf("%s dropped", k)
			}
		default:
			if out.Get(k) != "" {
				t.Fatalf("hop-by-hop %s leaked", k)
			}
		}
	}
	if len(h) == 0 {
		t.Fatal("input mutated")
	}
}

func TestFilterResponseHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("Content-Length", "123")
	h.Set("Content-Encoding", "gzip")
	h.Set("ETag", `"x"`)
	h.Set("Transfer-Encoding", "chunked")
	h.Set("Content-Type", "application/json")
	h.Set("Accept-Ranges", "bytes")

	out := FilterResponseHeaders(h)
	for _, k := range []string{"Content-Length", "Content-Encoding", "ETag", "Transfer-Encoding"} {
		if out.Get(k) != "" {
			t.Fatalf("%s should be stripped", k)
		}
	}
	if out.Get("Content-Type") != "application/json" || out.Get("Accept-Ranges") != "bytes" {
		t.Fatal("semantic headers must survive")
	}
}

// ── 内容处理 ────────────────────────────────────────────────────

func gzipped(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMaybeGunzip(t *testing.T) {
	plain := []byte("hello")
	out, err := MaybeGunzip(plain)
	if err != nil || string(out) != "hello" {
		t.Fatalf("plain passthrough: %q %v", out, err)
	}

	payload := []byte(`{"name":"pkg"}`)
	out, err = MaybeGunzip(gzipped(t, payload))
	if err != nil || !bytes.Equal(out, payload) {
		t.Fatalf("gunzip: %q %v", out, err)
	}

	// 只有 magic 前缀但内容损坏：必须原样返回而不是报错（索引页不能被代理打挂）
	bogus := []byte{0x1f, 0x8b, 0x00, 0x01}
	if out, err := MaybeGunzip(bogus); err != nil || !bytes.Equal(out, bogus) {
		t.Fatalf("corrupt gzip: %q %v", out, err)
	}
	// 截断的 gzip 也必须原样返回
	full := gzipped(t, payload)
	if out, err := MaybeGunzip(full[:len(full)-3]); err != nil || len(out) == 0 {
		t.Fatalf("truncated gzip: %q %v", out, err)
	}
	if out, err := MaybeGunzip(nil); err != nil || len(out) != 0 {
		t.Fatalf("nil input: %q %v", out, err)
	}
	// 一个字节的输入走 short-circuit
	if out, err := MaybeGunzip([]byte{0x1f}); err != nil || len(out) != 1 {
		t.Fatalf("one byte: %q %v", out, err)
	}
}

func TestDetectContentType(t *testing.T) {
	cases := []struct {
		name    string
		upCT    string
		body    string
		want    string
		contain string
	}{
		{"json-by-header", "application/json", `{}`, "", "application/vnd.pypi.simple.v1+json"},
		{"pypi-json-header", "application/vnd.pypi.simple.v1+json", `{}`, "", "application/vnd.pypi.simple.v1+json"},
		{"html-header", "text/html; charset=utf-8", `<a>`, "", "text/html; charset=utf-8"},
		{"pypi-html-header", "application/vnd.pypi.simple.v1+html", `<a>`, "", "application/vnd.pypi.simple.v1+html"},
		{"sniff-json-object", "application/octet-stream", `{"a":1}`, "", "application/vnd.pypi.simple.v1+json"},
		{"sniff-json-array", "", `[1]`, "", "application/vnd.pypi.simple.v1+json"},
		{"sniff-html", "application/x-gzip", `<html>`, "", "text/html; charset=utf-8"},
		{"empty-body", "application/octet-stream", "", "", "text/html; charset=utf-8"},
	}
	for _, c := range cases {
		got := DetectContentType(c.upCT, []byte(c.body))
		if c.want != "" && got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		if c.contain != "" && !bytes.Contains([]byte(got), []byte(c.contain)) {
			t.Errorf("%s: got %q, want contains %q", c.name, got, c.contain)
		}
	}
}

var _ = io.Discard
