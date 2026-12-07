package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	hfhandler "github.com/nihaoyanzu/cistern/internal/handlers/huggingface"
	"github.com/nihaoyanzu/cistern/internal/platform"
	"github.com/nihaoyanzu/cistern/internal/traffic"
)

func (s *Server) getHFFiles(w http.ResponseWriter, r *http.Request) {
	ref, _, ok := hfhandler.SplitRepoFileSelector(r.URL.Query().Get("repo"))
	if !ok {
		http.Error(w, "invalid Hugging Face repository", http.StatusBadRequest)
		return
	}
	cfg := s.cfg.Get()
	pcfg, enabled := cfg.Platforms["huggingface"]
	if !enabled || !pcfg.Enabled {
		http.Error(w, "Hugging Face module disabled", http.StatusBadRequest)
		return
	}
	p := platform.ByName("huggingface")
	auth, ok := p.(platform.UpstreamAuther)
	if !ok {
		http.Error(w, "Hugging Face authentication unavailable", http.StatusInternalServerError)
		return
	}
	headers := http.Header{}
	if err := auth.InjectUpstreamAuth(r.Context(), headers, cfg, ""); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	treeURL := hfhandler.TreeAPIURL(pcfg.Upstream, ref.RepoType, ref.ID, ref.Revision)
	treeURL += "&limit=100"
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		queryURL, _ := url.Parse(treeURL)
		query := queryURL.Query()
		query.Set("cursor", cursor)
		queryURL.RawQuery = query.Encode()
		treeURL = queryURL.String()
	}
	status, responseHeaders, body, err := s.prefetch.ProxyBytes(r.Context(), http.MethodGet, treeURL, headers, nil, "huggingface", false)
	if status == http.StatusTooManyRequests {
		message := "Hugging Face rate limit reached"
		if retryAfter := responseHeaders.Get("Retry-After"); retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
			message += "; retry after " + retryAfter
		}
		http.Error(w, message, http.StatusTooManyRequests)
		return
	}
	if err != nil || status < 200 || status >= 300 {
		http.Error(w, "Hugging Face tree request failed", http.StatusBadGateway)
		return
	}
	entries, err := hfhandler.ParseTreeEntries(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	fileUpstream := strings.TrimRight(pcfg.FileUpstream, "/")
	files := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		if !strings.EqualFold(entry.Type, "file") || entry.Path == "" {
			continue
		}
		files = append(files, map[string]any{
			"path": entry.Path,
			"size": entry.Size,
			"url":  hfhandler.ResolveFileURL(fileUpstream, ref.RepoType, ref.ID, ref.Revision, entry.Path),
		})
	}
	var nextCursor string
	for _, link := range strings.Split(responseHeaders.Get("Link"), ",") {
		if !strings.Contains(link, `rel="next"`) {
			continue
		}
		start, end := strings.Index(link, "<"), strings.Index(link, ">")
		if start >= 0 && end > start {
			if nextURL, err := url.Parse(link[start+1 : end]); err == nil {
				nextCursor = nextURL.Query().Get("cursor")
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": files, "next_cursor": nextCursor})
}

func (s *Server) downloadPackageEntry(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	expires, err := strconv.ParseInt(r.URL.Query().Get("expires"), 10, 64)
	if err != nil || time.Now().Unix() > expires || expires > time.Now().Add(2*time.Minute).Unix() {
		http.Error(w, "download link expired", http.StatusForbidden)
		return
	}
	signature, err := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("signature"))
	if err != nil || !hmac.Equal(signature, s.downloadSignature(key, expires)) {
		http.Error(w, "invalid download link", http.StatusForbidden)
		return
	}
	entry, file, ok := s.cache.Open(key)
	if !ok {
		http.Error(w, "cached file missing", http.StatusNotFound)
		return
	}
	defer file.Close()
	name := "download"
	if u, err := url.Parse(entry.SourceURL); err == nil {
		name = path.Base(u.Path)
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	// 走 CountWriter，让管理台「从本地缓存下载」也计入下行分发速率并留一条访问记录；
	// 否则这条路径完全绕过统计，仪表盘看不出有人在下文件。
	cw := &traffic.CountWriter{ResponseWriter: w, Rec: s.traffic}
	status := "ok"
	if _, err := s.dl.ServeCachedFile(cw, entry, file, false, "", "HIT"); err != nil {
		status = "error"
	}
	if s.traffic != nil {
		s.traffic.Record(traffic.Access{
			IP:       traffic.ClientIP(r),
			Method:   r.Method,
			Path:     name,
			Platform: platformOfEntry(*entry),
			Bytes:    cw.N,
			Cache:    "HIT",
			Status:   status,
		})
	}
}

func (s *Server) getPackageDownloadLink(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.URL.Query().Get("key"))
	if _, ok := s.cache.Get(key); !ok {
		http.Error(w, "cached file missing", http.StatusNotFound)
		return
	}
	expires := time.Now().Add(time.Minute).Unix()
	query := url.Values{
		"key":       {key},
		"expires":   {strconv.FormatInt(expires, 10)},
		"signature": {base64.RawURLEncoding.EncodeToString(s.downloadSignature(key, expires))},
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": "/api/v1/packages/entry/file?" + query.Encode()})
}

func (s *Server) downloadSignature(key string, expires int64) []byte {
	mac := hmac.New(sha256.New, s.downloadSecret)
	_, _ = fmt.Fprintf(mac, "%s\n%d", key, expires)
	return mac.Sum(nil)
}
