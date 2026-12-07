package downloader

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type headProbeTransport func(*http.Request) (*http.Response, error)

func (f headProbeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHeadPreservesRangeProbeRateLimit(t *testing.T) {
	client := &http.Client{Transport: headProbeTransport(func(req *http.Request) (*http.Response, error) {
		status := http.StatusOK
		header := http.Header{}
		if req.Method == http.MethodGet {
			status = http.StatusTooManyRequests
			header.Set("Retry-After", "7")
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader("")), Request: req, ContentLength: -1}, nil
	})}
	engine := &Engine{headClient: client}
	_, _, _, _, err := engine.headWithETag(context.Background(), Options{URL: "https://example.com/file"})
	var failure *FailError
	if !errors.As(err, &failure) || failure.Status != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %v", err)
	}
}
