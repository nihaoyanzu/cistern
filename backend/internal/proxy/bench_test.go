package proxy

import (
	"errors"
	"fmt"
	"testing"
)

func BenchmarkMatchETag(b *testing.B) {
	inm := `"aaa", "bbb", "ccc", "ddd", W/"eee"`
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if !matchETag(inm, `"ddd"`) {
			b.Fatal("expected match")
		}
	}
}

func BenchmarkUpstreamErrorStatus(b *testing.B) {
	errs := []error{
		nil,
		errors.New("401 unauthorized"),
		errors.New("upstream returned 502 bad gateway"),
		errors.New("context deadline exceeded"),
		errors.New("404 not found"),
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = upstreamErrorStatus(errs[i%len(errs)])
	}
}

func BenchmarkIndexContentType(b *testing.B) {
	body := []byte(`<!DOCTYPE html><html><head><title>Simple Index</title></head><body></body></html>`)
	accepts := []string{"", "text/html", "application/vnd.pypi.simple.v1+json"}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = indexContentType(nil, "text/html; charset=utf-8", accepts[i%len(accepts)], body)
	}
}

func BenchmarkCacheLabelForErr(b *testing.B) {
	errs := []error{
		nil,
		errors.New("no_space_left"),
		errors.New("integrity mismatch: sha256"),
		fmt.Errorf("wrapped: %w", errors.New("upstream 429")),
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = cacheLabelForErr(errs[i%len(errs)])
	}
}
