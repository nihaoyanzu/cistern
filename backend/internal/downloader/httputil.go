package downloader

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"

	"go.uber.org/zap"
)

type progressWriter struct {
	w       io.Writer
	onWrite func(int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	n, err := p.w.Write(b)
	if n > 0 && p.onWrite != nil {
		p.onWrite(int64(n))
	}
	return n, err
}

func copyHeaders(req *http.Request, h http.Header) {
	if h == nil {
		return
	}
	for k, vals := range h {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
}

func isTransientNetErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNREFUSED) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	s := strings.ToLower(err.Error())
	switch {
	case strings.Contains(s, "tls handshake timeout"),
		strings.Contains(s, "timeout awaiting response headers"),
		strings.Contains(s, "i/o timeout"),
		strings.Contains(s, "connection reset"),
		strings.Contains(s, "connection refused"),
		strings.Contains(s, "unexpected eof"),
		strings.Contains(s, "broken pipe"),
		strings.Contains(s, "server closed idle connection"),
		strings.Contains(s, "http2: response body closed"),
		strings.Contains(s, "stream closed"),
		strings.Contains(s, "connection closed"),
		strings.Contains(s, "temporary"):
		return true
	default:
		return false
	}
}

// doGET 对无 body 的上游请求做瞬时错误重试（TLS 握手超时等）
func (e *Engine) doGET(ctx context.Context, method, rawURL string, headers http.Header, attempts int) (*http.Response, error) {
	if attempts <= 0 {
		attempts = 1
	}
	var last error
	for i := 0; i < attempts; i++ {
		if i > 0 {
			backoff := time.Duration(i) * 500 * time.Millisecond
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
			}
			if e.log != nil {
				e.log.Warn("upstream retry",
					zap.String("method", method),
					zap.String("url", rawURL),
					zap.Int("attempt", i+1),
					zap.Error(last),
				)
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
		if err != nil {
			return nil, err
		}
		copyHeaders(req, headers)
		req.Header.Del("Accept-Encoding")
		resp, err := e.client.Do(req)
		if err == nil {
			return resp, nil
		}
		last = err
		if !isTransientNetErr(err) {
			return nil, err
		}
	}
	return nil, last
}

// stripWeakETagPrefix 去掉 RFC 7232 的弱校验前缀（W/）。
func stripWeakETagPrefix(etag string) string {
	if len(etag) >= 2 && (etag[0] == 'W' || etag[0] == 'w') && etag[1] == '/' {
		return etag[2:]
	}
	return etag
}

// etagEquivalent 用弱比较判断两个 ETag 是否指代同一份内容（RFC 7232 §2.3.2）。
// 关键场景：hf-mirror 等镜像对 HEAD/首块返回强 ETag（"abc"），对 Range GET 返回弱 ETag（W/"abc"）——
// 裸字符串比较会把同一份文件判成内容变更，导致进度作废、整包重下、续传反复失败。
func etagEquivalent(a, b string) bool {
	a = strings.TrimSpace(a)
	b = strings.TrimSpace(b)
	if a == "" || b == "" {
		return false
	}
	return stripWeakETagPrefix(a) == stripWeakETagPrefix(b)
}

// etagChanged 上游未给 ETag 时视为未变更，避免丢失校验能力的上游直接失败。
func etagChanged(expected, actual string) bool {
	if actual == "" {
		return false
	}
	return !etagEquivalent(expected, actual)
}

func (e *Engine) logETagMismatch(opt Options, resp *http.Response, stage, expected, actual string, offset int64) {
	if e.log == nil {
		return
	}
	var responseHost string
	if resp.Request != nil && resp.Request.URL != nil {
		responseHost = resp.Request.URL.Hostname()
	}
	e.log.Warn("upstream etag mismatch",
		zap.String("platform", opt.Platform),
		zap.String("stage", stage),
		zap.String("response_host", responseHost),
		zap.Int("status", resp.StatusCode),
		zap.Int64("offset", offset),
		zap.String("expected_etag", expected),
		zap.String("actual_etag", actual),
	)
}
