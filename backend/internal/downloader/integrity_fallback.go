package downloader

import (
	"net/http"
	"net/url"
	"strings"
)

// integrityFallbackURL derives the official PyPI file URL only when a known
// SHA-256 can verify its bytes. A supplied URL is primarily for controlled tests.
func integrityFallbackURL(opt Options) string {
	if opt.Platform != "pypi" || len(opt.ExpectedSHA256) != 64 || !isHex64(opt.ExpectedSHA256) {
		return ""
	}
	if opt.IntegrityFallbackURL != "" {
		return opt.IntegrityFallbackURL
	}
	u, err := url.Parse(opt.metaSource())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	if strings.EqualFold(u.Hostname(), "files.pythonhosted.org") {
		return ""
	}
	path := u.EscapedPath()
	i := strings.Index(path, "/packages/")
	if i < 0 {
		return ""
	}
	return "https://files.pythonhosted.org" + path[i:]
}

func withIntegrityFallback(opt Options, fallback string) Options {
	opt.URL = fallback
	opt.HasKnownSize = false
	opt.KnownSize = 0
	opt.IdentityETag = ""
	opt.Headers = http.Header{}
	opt.OnAuthFail = nil
	return opt
}

func badDigestSourceKey(opt Options) string {
	return opt.metaSource() + "#sha256=" + strings.ToLower(opt.ExpectedSHA256)
}
