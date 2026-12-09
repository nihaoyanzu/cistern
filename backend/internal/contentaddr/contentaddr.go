// Package contentaddr 识别内容寻址（content-addressed）下载地址里的内容摘要。
//
// PyPI / warehouse 把文件放在 /packages/<ab>/<cd>/<60 hex>/<filename>，
// 其中 60 位十六进制与前两段拼起来是文件内容的 blake2b-256。
// 有了它，即使请求没经过 /simple 索引，也能对文件做可信校验。
package contentaddr

import (
	"net/url"
	"path"
	"strings"
)

const (
	prefix    = "blake2b:"
	hexDigits = 64
)

// Digest 从内容寻址路径提取 "blake2b:<64 hex>"。
// 不是该布局、或指向附属文件（*.metadata 等与主文件内容不同）时返回 ok=false。
func Digest(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	p := raw
	if u, err := url.Parse(raw); err == nil && u.Path != "" {
		p = u.Path
	}
	base := path.Base(p)
	if base == "." || base == "/" || strings.HasSuffix(strings.ToLower(base), ".metadata") {
		return "", false
	}
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, seg := range segs {
		if seg != "packages" || i+3 >= len(segs) {
			continue
		}
		a, b, c := segs[i+1], segs[i+2], segs[i+3]
		if len(a) != 2 || len(b) != 2 || len(c) != 60 {
			return "", false
		}
		sum := strings.ToLower(a + b + c)
		if len(sum) != hexDigits || !isHex(sum) {
			return "", false
		}
		return prefix + sum, true
	}
	return "", false
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}
