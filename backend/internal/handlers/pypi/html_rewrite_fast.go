package pypi

import (
	"bytes"
	"html"
)

// 这些辅助函数刻意避免在整页 HTML（PyPI 根索引可达数百 KB）上跑多轮
// 大小写不敏感正则：regexp 的 Unicode SimpleFold 会让每轮扫描慢一个数量级。
// 手写扫描只按字节做 ASCII 折叠，同时保留原始大小写与引号风格。

func foldASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

func equalFoldASCII(b []byte, s string) bool {
	if len(b) < len(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if foldASCII(b[i]) != foldASCII(s[i]) {
			return false
		}
	}
	return true
}

// indexFoldASCII 在 hay 中查找 needle（ASCII 大小写不敏感），返回字节下标。
func indexFoldASCII(hay []byte, needle string) int {
	if needle == "" {
		return 0
	}
	first := foldASCII(needle[0])
	for i := 0; i+len(needle) <= len(hay); i++ {
		if foldASCII(hay[i]) != first {
			continue
		}
		if equalFoldASCII(hay[i:i+len(needle)], needle) {
			return i
		}
	}
	return -1
}

func containsFoldASCII(hay []byte, needle string) bool {
	return indexFoldASCII(hay, needle) >= 0
}

// rewriteHrefAttrs 等价于旧的 hrefAttrRe.ReplaceAllFunc，但不再使用正则。
func rewriteHrefAttrs(body []byte, hosts map[string]struct{}, proxyBase string, prefixes []string) []byte {
	out := make([]byte, 0, len(body)+len(body)/16)
	i := 0
	for i < len(body) {
		rel := indexFoldASCII(body[i:], "href=")
		if rel < 0 {
			out = append(out, body[i:]...)
			break
		}
		eq := i + rel + len("href=")
		if eq >= len(body) || (body[eq] != '"' && body[eq] != '\'') {
			out = append(out, body[i:eq]...)
			i = eq
			continue
		}
		quote := body[eq]
		valStart := eq + 1
		relEnd := bytes.IndexByte(body[valStart:], quote)
		if relEnd < 0 {
			out = append(out, body[i:]...)
			break
		}
		valEnd := valStart + relEnd
		out = append(out, body[i:valStart]...)
		out = append(out, rewriteOneURL(string(body[valStart:valEnd]), hosts, proxyBase, prefixes)...)
		out = append(out, quote)
		// 与旧正则一致：值不能为空，空值原样保留。
		i = valEnd + 1
	}
	return out
}

// tagEnd 返回从 start 开始的标签结束 '>' 下标，跳过引号内的 '>'。
func tagEnd(body []byte, start int) int {
	var quote byte
	for i := start; i < len(body); i++ {
		c := body[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
		case '>':
			return i
		}
	}
	return -1
}

// hrefValuesSuffixWheel 判断 <a> 标签内是否存在以 .whl（可带 #fragment）结尾的 href。
func hrefValuesSuffixWheel(tag []byte) bool {
	i := 0
	for {
		rel := indexFoldASCII(tag[i:], "href=")
		if rel < 0 {
			return false
		}
		eq := i + rel + len("href=")
		if eq >= len(tag) || (tag[eq] != '"' && tag[eq] != '\'') {
			i = eq
			continue
		}
		quote := tag[eq]
		valStart := eq + 1
		relEnd := bytes.IndexByte(tag[valStart:], quote)
		if relEnd < 0 {
			return false
		}
		valEnd := valStart + relEnd
		val := tag[valStart:valEnd]
		if frag := bytes.IndexByte(val, '#'); frag >= 0 {
			val = val[:frag]
		}
		val = bytes.TrimSpace(val)
		if len(val) >= len(".whl") && equalFoldASCII(val[len(val)-len(".whl"):], ".whl") {
			return true
		}
		i = valEnd + 1
	}
}

// injectWheelMetadata 为 wheel 链接注入 PEP 658 data-dist-info-metadata。
func injectWheelMetadata(body []byte) []byte {
	out := make([]byte, 0, len(body)+len(body)/32)
	i := 0
	for i < len(body) {
		rel := indexFoldASCII(body[i:], "<a")
		if rel < 0 {
			out = append(out, body[i:]...)
			break
		}
		tagStart := i + rel
		if tagStart+2 >= len(body) || !isHTMLSpace(body[tagStart+2]) {
			out = append(out, body[i:tagStart+2]...)
			i = tagStart + 2
			continue
		}
		gt := tagEnd(body, tagStart+2)
		if gt < 0 {
			out = append(out, body[i:]...)
			break
		}
		tag := body[tagStart:gt]
		if containsFoldASCII(tag, "data-dist-info-metadata") || containsFoldASCII(tag, "data-core-metadata") || !hrefValuesSuffixWheel(tag) {
			out = append(out, body[i:gt+1]...)
			i = gt + 1
			continue
		}
		// 与旧正则一致：metadata 插在标签尾空白之前。
		insert := gt
		for insert > tagStart && isHTMLSpace(body[insert-1]) {
			insert--
		}
		out = append(out, body[i:insert]...)
		out = append(out, ` data-dist-info-metadata="true"`...)
		out = append(out, body[insert:gt+1]...)
		i = gt + 1
	}
	return out
}

func isHTMLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f'
}

// unescapeRequiresPythonAttrs 把 data-requires-python 中的 HTML 实体还原。
func unescapeRequiresPythonAttrs(body []byte) []byte {
	out := make([]byte, 0, len(body)+len(body)/64)
	i := 0
	for i < len(body) {
		rel := indexFoldASCII(body[i:], "data-requires-python=")
		if rel < 0 {
			out = append(out, body[i:]...)
			break
		}
		eq := i + rel + len("data-requires-python=")
		if eq >= len(body) || (body[eq] != '"' && body[eq] != '\'') {
			out = append(out, body[i:eq]...)
			i = eq
			continue
		}
		quote := body[eq]
		valStart := eq + 1
		relEnd := bytes.IndexByte(body[valStart:], quote)
		if relEnd < 0 {
			out = append(out, body[i:]...)
			break
		}
		valEnd := valStart + relEnd
		raw := string(body[valStart:valEnd])
		un := html.UnescapeString(raw)
		if un == raw {
			out = append(out, body[i:valEnd+1]...)
			i = valEnd + 1
			continue
		}
		out = append(out, body[i:valStart]...)
		out = append(out, un...)
		out = append(out, quote)
		i = valEnd + 1
	}
	return out
}
