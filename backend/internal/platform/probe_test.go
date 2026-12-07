package platform

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProbeGETTruncatesAndSendsHeaders(t *testing.T) {
	var gotUA, gotExtra, gotAccept string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAccept = r.Header.Get("Accept")
		gotExtra = r.Header.Get("X-Test")
		_, _ = w.Write([]byte(strings.Repeat("a", 1000)))
	}))
	defer srv.Close()

	status, body, err := ProbeGETHeaders(context.Background(), srv.Client(), srv.URL, 32, http.Header{"X-Test": {"1"}})
	if err != nil {
		t.Fatal(err)
	}
	if status != 200 || len(body) != 32 {
		t.Fatalf("status=%d len=%d", status, len(body))
	}
	if gotUA != "cistern-access-test/1.0" || gotAccept != "*/*" || gotExtra != "1" {
		t.Fatalf("headers ua=%q accept=%q extra=%q", gotUA, gotAccept, gotExtra)
	}
}

func TestProbeGETDefaultsMaxBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("b", 100<<10)))
	}))
	defer srv.Close()
	_, body, err := ProbeGET(context.Background(), srv.Client(), srv.URL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) != 64<<10 {
		t.Fatalf("default limit = %d", len(body))
	}
}

func TestProbeGETInvalidURLAndBadContext(t *testing.T) {
	if _, _, err := ProbeGET(context.Background(), http.DefaultClient, "://bad", 10); err == nil {
		t.Fatal("expected request build error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := ProbeGET(ctx, http.DefaultClient, "http://127.0.0.1:1/", 10)
	if err == nil {
		t.Fatal("expected canceled request error")
	}
}

func TestProbeHEAD(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("method = %s", r.Method)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	status, err := ProbeHEAD(context.Background(), srv.Client(), srv.URL)
	if err != nil || status != http.StatusNoContent {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if _, err := ProbeHEAD(context.Background(), srv.Client(), "://bad"); err == nil {
		t.Fatal("expected build error")
	}
}

func TestProbeRangeGET(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Range"); got != "bytes=5-9" {
			t.Errorf("range = %q", got)
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte("hello"))
	}))
	defer srv.Close()
	status, body, err := ProbeRangeGETHeaders(context.Background(), srv.Client(), srv.URL, 5, 9, http.Header{"X-A": {"b"}})
	if err != nil || status != http.StatusPartialContent || string(body) != "hello" {
		t.Fatalf("status=%d body=%q err=%v", status, body, err)
	}
	if _, _, err := ProbeRangeGET(context.Background(), srv.Client(), "://bad", 0, 1); err == nil {
		t.Fatal("expected build error")
	}
}

func TestProbeDownloadSample(t *testing.T) {
	cases := []struct {
		name    string
		handler http.Handler
		ok      bool
	}{
		{"range ok", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("data"))
		}), true},
		{"range unsupported falls back to GET", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Range") != "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte("full"))
		}), true},
		{"always 404", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}), false},
		{"empty body", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()
			chk := ProbeDownloadSample(context.Background(), srv.Client(), "dl", srv.URL, nil)
			if chk.OK != tc.ok {
				t.Fatalf("ok=%v want %v detail=%s", chk.OK, tc.ok, chk.Detail)
			}
			if chk.Name != "dl" {
				t.Fatalf("name = %q", chk.Name)
			}
		})
	}
}

func TestProbeDownloadSamplePreconditions(t *testing.T) {
	for _, u := range []string{"", "  ", "/"} {
		if chk := ProbeDownloadSample(context.Background(), http.DefaultClient, "x", u, nil); chk.OK {
			t.Fatalf("url %q should fail", u)
		}
	}
	// 连接失败：Range 与 GET 都报错，detail 中应包含两次错误。
	chk := ProbeDownloadSample(context.Background(), &http.Client{Timeout: time.Second}, "x", "http://127.0.0.1:1/x", nil)
	if chk.OK {
		t.Fatal("expected failure")
	}
	if !strings.Contains(chk.Detail, "Range") || !strings.Contains(chk.Detail, "GET") {
		t.Fatalf("detail = %q", chk.Detail)
	}
}

func TestProbeURLReachable(t *testing.T) {
	cases := []struct {
		status int
		ok     bool
	}{
		{200, true},
		{302, true},
		{399, true},
		{400, false},
		{500, false},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
		}))
		chk := ProbeURLReachable(context.Background(), srv.Client(), "p", srv.URL)
		srv.Close()
		if chk.OK != tc.ok {
			t.Fatalf("status %d ok=%v want %v", tc.status, chk.OK, tc.ok)
		}
	}
	for _, u := range []string{"", "/"} {
		if chk := ProbeURLReachable(context.Background(), http.DefaultClient, "p", u); chk.OK {
			t.Fatalf("url %q should fail", u)
		}
	}
	chk := ProbeURLReachable(context.Background(), &http.Client{Timeout: time.Second}, "p", "http://127.0.0.1:1/")
	if chk.OK || !strings.Contains(chk.Detail, "127.0.0.1") {
		t.Fatalf("chk = %+v", chk)
	}
}

func TestJoinURL(t *testing.T) {
	cases := [][3]string{
		{"http://a/", "x", "http://a/x"},
		{"http://a", "/x", "http://a/x"},
		{" http://a/// ", " x ", "http://a/ x "},
		{"", "x", ""},
		{"http://a", "", "http://a/"},
	}
	for _, c := range cases {
		if got := JoinURL(c[0], c[1]); got != c[2] {
			t.Fatalf("JoinURL(%q,%q)=%q want %q", c[0], c[1], got, c[2])
		}
	}
}

func TestCopyExtraHeaders(t *testing.T) {
	dst := http.Header{}
	copyExtraHeaders(dst, nil)
	if len(dst) != 0 {
		t.Fatal("nil extra should be no-op")
	}
	copyExtraHeaders(dst, http.Header{"A": {"1", "2"}})
	if got := dst.Values("A"); len(got) != 1 || got[0] != "2" {
		t.Fatalf("values = %v", got)
	}
}

func TestNewOutboundClientDirectIgnoresEnvProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	c := NewOutboundClient("", 0)
	req, _ := http.NewRequest(http.MethodGet, "http://example.com/", nil)
	u, err := c.Transport.(*http.Transport).Proxy(req)
	if err != nil || u != nil {
		t.Fatalf("proxy = %v err = %v", u, err)
	}
	if c.Timeout != 30*time.Second {
		t.Fatalf("timeout = %v", c.Timeout)
	}
}

func TestNewOutboundClientExplicitProxy(t *testing.T) {
	c := NewOutboundClient(" http://127.0.0.1:3128 ", 5*time.Second)
	req, _ := http.NewRequest(http.MethodGet, "https://example.com/", nil)
	u, err := c.Transport.(*http.Transport).Proxy(req)
	if err != nil || u == nil || u.Host != "127.0.0.1:3128" {
		t.Fatalf("proxy = %v err = %v", u, err)
	}
	if c.Timeout != 5*time.Second {
		t.Fatalf("timeout = %v", c.Timeout)
	}
	// 非法代理串必须安全回退直连，而不是返回错误。
	for _, bad := range []string{"://bad", "not a url", " http://"} {
		bc := NewOutboundClient(bad, time.Second)
		u, err := bc.Transport.(*http.Transport).Proxy(req)
		if err != nil || u != nil {
			t.Fatalf("bad proxy %q → %v, %v", bad, u, err)
		}
	}
}

func TestNewOutboundClientRedirectLimit(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL, http.StatusFound)
	}))
	defer srv.Close()
	c := NewOutboundClient("", time.Second)
	_, err := c.Get(srv.URL)
	if err == nil || !strings.Contains(err.Error(), "too many redirects") {
		t.Fatalf("err = %v", err)
	}
}

func TestNewOutboundClientHonorsProxy(t *testing.T) {
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	var proxied bool
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxied = true
		w.WriteHeader(http.StatusOK)
	}))
	defer proxySrv.Close()
	c := NewOutboundClient(proxySrv.URL, 2*time.Second)
	resp, err := c.Get("http://example.invalid/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if !proxied {
		t.Fatal("request did not go through configured proxy")
	}
}
