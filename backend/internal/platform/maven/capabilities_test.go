package maven

import (
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/config"
)

func TestFirstHexToken(t *testing.T) {
	sum := strings.Repeat("a1", 32)
	cases := map[string]string{
		sum:                                sum,
		sum + "  artifact.jar\n":           sum,
		"  " + strings.ToUpper(sum) + "\n": sum,
		"not-a-checksum":                   "",
		strings.Repeat("z", 64):            "",
	}
	for input, want := range cases {
		if got := firstHexToken(input, 64); got != want {
			t.Fatalf("firstHexToken(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSeedExpectedDigestFetchesSHA256Sidecar(t *testing.T) {
	sum := strings.Repeat("12", 32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			_, _ = w.Write([]byte(sum + "  a-1.0.jar\n"))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	p := &MavenPlatform{}
	target := srv.URL + "/com/acme/a/1.0/a-1.0.jar"
	if got := p.SeedExpectedDigest(context.Background(), target, config.Config{}); got != sum {
		t.Fatalf("seed = %q, want %q", got, sum)
	}
	// 第二次走 30 分钟记忆，不再请求上游
	srv.Close()
	if got := p.SeedExpectedDigest(context.Background(), target, config.Config{}); got != sum {
		t.Fatalf("cached seed = %q, want %q", got, sum)
	}
}

func TestSeedExpectedDigestFallsBackToSHA512AndSkipsNonArtifacts(t *testing.T) {
	raw := sha512.Sum512([]byte("artifact-bytes"))
	hexSum := hex.EncodeToString(raw[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha512") {
			_, _ = w.Write([]byte(hexSum))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	p := &MavenPlatform{}
	got := p.SeedExpectedDigest(context.Background(), srv.URL+"/com/acme/a/1.0/a-1.0.jar", config.Config{})
	want := "sha512-" + base64.StdEncoding.EncodeToString(raw[:])
	if got != want {
		t.Fatalf("sha512 seed = %q, want %q", got, want)
	}

	for _, target := range []string{
		srv.URL + "/com/acme/a/maven-metadata.xml",
		srv.URL + "/com/acme/a/1.0/a-1.0.jar.sha1",
	} {
		if got := p.SeedExpectedDigest(context.Background(), target, config.Config{}); got != "" {
			t.Fatalf("non-artifact %s seeded %q", target, got)
		}
	}
}

func TestSeedExpectedDigestUsesSHA1WhenOnlySidecar(t *testing.T) {
	sum := strings.Repeat("ab", 20)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha1") {
			_, _ = w.Write([]byte(sum))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	p := &MavenPlatform{}
	target := srv.URL + "/com/acme/only-sha1/1.0/only-sha1-1.0.jar"
	if got := p.SeedExpectedDigest(context.Background(), target, config.Config{}); got != "sha1:"+sum {
		t.Fatalf("sha1 seed = %q, want %q", got, "sha1:"+sum)
	}
}
