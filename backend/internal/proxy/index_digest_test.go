package proxy

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"

	"github.com/nihaoyanzu/cistern/internal/platform"
)

type digestStubPlatform struct {
	platform.Platform
	digest string
}

func (p digestStubPlatform) ExpectedIndexDigest(string, string, http.Header) string {
	return p.digest
}

func TestVerifyIndexBody(t *testing.T) {
	body := []byte(`{"schemaVersion":2}`)
	sum := sha256.Sum256(body)
	hexSum := hex.EncodeToString(sum[:])

	if err := verifyIndexBody(digestStubPlatform{digest: hexSum}, "/v2/x/manifests/latest", "", nil, body); err != nil {
		t.Fatalf("matching digest rejected: %v", err)
	}
	if err := verifyIndexBody(digestStubPlatform{digest: "00" + hexSum[2:]}, "/v2/x/manifests/latest", "", nil, body); err == nil {
		t.Fatal("mismatched digest accepted")
	}
	// 没有摘要能力的平台（普通索引）直接跳过
	if err := verifyIndexBody(digestStubPlatform{}, "/pypi/simple/x/", "", nil, body); err != nil {
		t.Fatalf("empty digest should skip verification: %v", err)
	}
}
