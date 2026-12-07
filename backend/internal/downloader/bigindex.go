package downloader

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nihaoyanzu/cistern/internal/traffic"
)

// progressReadCloser 统计已读字节并回调（用于超大索引的进度展示）。
type progressReadCloser struct {
	r       io.Reader
	done    int64
	total   int64
	report  func(done, total int64)
	traffic *traffic.Recorder
}

func (p *progressReadCloser) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.done += int64(n)
		if p.traffic != nil {
			p.traffic.AddDownload(int64(n))
		}
		if p.report != nil {
			p.report(p.done, p.total)
		}
	}
	return n, err
}

// FetchBigIndex 拉取超大索引（PyPI 根包名索引），与普通包请求的零压缩策略不同：
// 这里主动协商 gzip 并把解压后的正文交给调用方，传输量通常只有明文的三分之一以下。
// onProgress 收到的字节数是「已收压缩字节 / 压缩总长」，可直接当百分比用。
func (e *Engine) FetchBigIndex(ctx context.Context, rawURL string, onProgress func(done, total int64)) ([]byte, error) {
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * time.Second):
			}
		}
		data, err := e.fetchBigIndexOnce(ctx, rawURL, onProgress)
		if err == nil {
			return data, nil
		}
		last = err
		if !isTransientNetErr(err) {
			return nil, err
		}
	}
	return nil, last
}

func (e *Engine) fetchBigIndexOnce(ctx context.Context, rawURL string, onProgress func(done, total int64)) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	// transport DisableCompression=true：必须自己声明并自己解压
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("Accept", "text/html,application/vnd.pypi.simple.v1+json;q=0.9,*/*;q=0.8")
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, statusError(resp.StatusCode, resp.Header, false)
	}

	var body io.Reader = &progressReadCloser{
		r:       resp.Body,
		total:   resp.ContentLength,
		report:  onProgress,
		traffic: e.traffic,
	}
	if strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "gzip") ||
		strings.EqualFold(strings.TrimSpace(resp.Header.Get("Content-Encoding")), "x-gzip") {
		gz, gzErr := gzip.NewReader(body)
		if gzErr != nil {
			return nil, fmt.Errorf("gzip index: %w", gzErr)
		}
		defer gz.Close()
		body = gz
	}
	var buf bytes.Buffer
	if resp.ContentLength > 0 {
		buf.Grow(int(resp.ContentLength) * 3)
	}
	if _, err := io.Copy(&buf, body); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
