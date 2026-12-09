// Package gitsha1 计算 git blob 对象 ID（sha1("blob <size>\0" + 内容)）。
//
// Hugging Face Hub 对非 LFS 文件返回的 ETag 就是 git blob 对象 ID，
// tree API 里这类文件的 oid 也是它；带上 blob 头才能校验，
// 与普通 sha1(内容) 不是一回事。
package gitsha1

import (
	"crypto/sha1"
	"encoding/hex"
	"hash"
	"io"
	"os"
	"strconv"
	"strings"
)

// Header 返回 git blob 对象头。
func Header(size int64) []byte {
	return []byte("blob " + strconv.FormatInt(size, 10) + "\x00")
}

// WriteHeader 把对象头写入摘要器；随后写入文件正文即可得到对象 ID。
func WriteHeader(h hash.Hash, size int64) {
	_, _ = h.Write(Header(size))
}

// File 计算文件的 git blob sha1（小写 hex）。
func File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	h := sha1.New()
	WriteHeader(h, info.Size())
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Valid 判断是否为 40 位十六进制对象 ID。
func Valid(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
