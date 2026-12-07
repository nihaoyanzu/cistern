package downloader

import (
	"net/http"
	"sync"
	"testing"
)

func TestProxySwitchConcurrentWithProxyLookup(t *testing.T) {
	engine := New(nil, nil, "", nil, nil, nil)
	transport := unwrapHTTPTransport(engine.client.Transport)
	req, err := http.NewRequest(http.MethodGet, "https://example.test/file", nil)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	workers.Add(2)
	go func() {
		defer workers.Done()
		for i := 0; i < 100; i++ {
			engine.SetUpstreamProxy("http://proxy.test:8080")
		}
	}()
	go func() {
		defer workers.Done()
		for i := 0; i < 100; i++ {
			_, _ = transport.Proxy(req)
		}
	}()
	workers.Wait()
	proxyURL, err := transport.Proxy(req)
	if err != nil || proxyURL == nil || proxyURL.Host != "proxy.test:8080" {
		t.Fatalf("updated proxy = %v, err=%v", proxyURL, err)
	}
}

func TestProxyDisabledUsesDirectConnection(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://environment.test:8080")
	engine := New(nil, nil, "", nil, nil, nil)
	transport := unwrapHTTPTransport(engine.client.Transport)
	req, err := http.NewRequest(http.MethodGet, "https://example.test/file", nil)
	if err != nil {
		t.Fatal(err)
	}
	if proxyURL, err := transport.Proxy(req); err != nil || proxyURL != nil {
		t.Fatalf("initial direct proxy = %v, err=%v", proxyURL, err)
	}
	engine.SetUpstreamProxy("http://proxy.test:8080")
	if proxyURL, err := transport.Proxy(req); err != nil || proxyURL == nil || proxyURL.Host != "proxy.test:8080" {
		t.Fatalf("enabled proxy = %v, err=%v", proxyURL, err)
	}
	engine.SetUpstreamProxy("")
	if proxyURL, err := transport.Proxy(req); err != nil || proxyURL != nil {
		t.Fatalf("disabled proxy = %v, err=%v", proxyURL, err)
	}
}
