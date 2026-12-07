package downloader

import "testing"

func TestIsHTMLContentType(t *testing.T) {
	cases := map[string]bool{
		"text/html":                true,
		"text/html; charset=utf-8": true,
		"TEXT/HTML":                true,
		"application/json":         false,
		"":                         false,
		"application/xhtml+xml":    false,
	}
	for in, want := range cases {
		if got := isHTMLContentType(in); got != want {
			t.Errorf("isHTMLContentType(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestLooksLikeDockerNonBlobJSON(t *testing.T) {
	cases := map[string]bool{
		"":                 false,
		"application/json": false,
		"application/vnd.docker.distribution.manifest.v2+json": true,
		"application/vnd.oci.image.manifest.v1+json":           true,
		"application/vnd.oci.image.index.v1+json":              true,
		"application/json; charset=utf-8; error":               true,
		"application/json; manifest":                           true,
		"text/plain":                                           false,
	}
	for in, want := range cases {
		if got := looksLikeDockerNonBlobJSON(in); got != want {
			t.Errorf("looksLikeDockerNonBlobJSON(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestParseLinkedSize(t *testing.T) {
	cases := map[string]int64{
		"":                    -1,
		"  ":                  -1,
		"0":                   0,
		"123456789":           123456789,
		" 42 ":                42,
		"-1":                  -1,
		"-42":                 -1,
		"abc":                 -1,
		"1.5":                 -1,
		"9223372036854775808": -1, // overflow
	}
	for in, want := range cases {
		if got := parseLinkedSize(in); got != want {
			t.Errorf("parseLinkedSize(%q) = %d, want %d", in, got, want)
		}
	}
}
