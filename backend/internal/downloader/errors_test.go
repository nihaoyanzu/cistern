package downloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"
)

func TestFailErrorError(t *testing.T) {
	var nilErr *FailError
	if got := nilErr.Error(); got != "" {
		t.Fatalf("nil FailError = %q", got)
	}
	cases := []struct {
		in   *FailError
		want string
	}{
		{&FailError{Code: "not_found", Msg: "404"}, "not_found: 404"},
		{&FailError{Code: "not_found"}, "not_found"},
		{&FailError{Msg: "boom"}, "boom"},
		{&FailError{Cause: errors.New("cause")}, "cause"},
		{&FailError{}, "download failed"},
	}
	for _, c := range cases {
		if got := c.in.Error(); got != c.want {
			t.Errorf("Error() = %q, want %q", got, c.want)
		}
	}
}

func TestFailErrorUnwrap(t *testing.T) {
	cause := errors.New("root")
	fe := &FailError{Cause: cause}
	if !errors.Is(fe, cause) {
		t.Fatal("Unwrap chain broken")
	}
}

func TestErrorCodeAndClassOf(t *testing.T) {
	if got := ErrorCode(nil); got != "" {
		t.Fatalf("nil ErrorCode = %q", got)
	}
	if got := ErrorCode(errors.New("plain")); got != "" {
		t.Fatalf("plain ErrorCode = %q", got)
	}
	fe := fail(CodeNotFound, "gone", ClassHard, nil)
	if got := ErrorCode(fe); got != CodeNotFound {
		t.Fatalf("ErrorCode = %q", got)
	}
	// 包装两层仍可识别
	wrapped := fmt.Errorf("outer: %w", fe)
	if got := ErrorCode(wrapped); got != CodeNotFound {
		t.Fatalf("wrapped ErrorCode = %q", got)
	}

	if got := ClassOf(nil); got != ClassOK {
		t.Fatalf("nil ClassOf = %v", got)
	}
	if got := ClassOf(fe); got != ClassHard {
		t.Fatalf("ClassOf fail = %v", got)
	}
	// 无 Class 的 FailError 回退到错误串分类
	if got := ClassOf(&FailError{Code: "x"}); got != ClassHard {
		t.Fatalf("fallback ClassOf = %v", got)
	}
	// 普通错误按内容分类
	if got := ClassOf(errors.New("chunk status 503")); got != ClassRateLimit {
		t.Fatalf("503 ClassOf = %v", got)
	}
	if got := ClassOf(context.Canceled); got != ClassCancel {
		t.Fatalf("cancel ClassOf = %v", got)
	}
}

func TestClassifyHTTP(t *testing.T) {
	cases := []struct {
		status   int
		canRetry bool
		wantCls  Class
		wantCode string
	}{
		{200, false, ClassOK, ""},
		{206, false, ClassOK, ""},
		{301, false, ClassOK, ""},
		{400, false, ClassHard, CodeBadContent},
		{401, false, ClassAuthPermanent, CodeAuthRequired},
		{401, true, ClassAuthRetry, CodeAuthFailed},
		{403, false, ClassAuthPermanent, CodeForbidden},
		{403, true, ClassAuthRetry, CodeAuthFailed},
		{404, false, ClassHard, CodeNotFound},
		{410, false, ClassHard, CodeNotFound},
		{418, false, ClassHard, CodeBadContent},
		{429, false, ClassRateLimit, CodeRateLimited},
		{503, false, ClassRateLimit, CodeRateLimited},
		{500, false, ClassTransient, CodeTransientExhausted},
		{502, false, ClassTransient, CodeTransientExhausted},
	}
	for _, c := range cases {
		got := classifyHTTP(c.status, c.canRetry, nil)
		if got.Class != c.wantCls || got.Code != c.wantCode || got.Status != c.status {
			t.Errorf("classifyHTTP(%d,%v) = %+v", c.status, c.canRetry, got)
		}
	}
}

func TestClassifyHTTPRetryAfter(t *testing.T) {
	h := http.Header{"Retry-After": {"120"}}
	c := classifyHTTP(429, false, h)
	if c.RetryAfter != 120*time.Second {
		t.Fatalf("retry after = %v", c.RetryAfter)
	}
	// 非法/日期形式忽略
	if c := classifyHTTP(429, false, http.Header{"Retry-After": {"Wed, 21 Oct 2015 07:28:00 GMT"}}); c.RetryAfter != 0 {
		t.Fatalf("date retry after = %v", c.RetryAfter)
	}
	if c := classifyHTTP(429, false, http.Header{"Retry-After": {"0"}}); c.RetryAfter != 0 {
		t.Fatalf("zero retry after = %v", c.RetryAfter)
	}
	if c := classifyHTTP(429, false, http.Header{"Retry-After": {"-5"}}); c.RetryAfter != 0 {
		t.Fatalf("negative retry after = %v", c.RetryAfter)
	}
}

func TestParseRetryAfter(t *testing.T) {
	if got := parseRetryAfter(""); got != 0 {
		t.Fatalf("empty = %v", got)
	}
	if got := parseRetryAfter(" 30 "); got != 30*time.Second {
		t.Fatalf("seconds = %v", got)
	}
	if got := parseRetryAfter("bogus"); got != 0 {
		t.Fatalf("bogus = %v", got)
	}
}

func TestClassifyUpstream(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want Class
		code string
	}{
		{"nil", nil, ClassOK, ""},
		{"cancel", context.Canceled, ClassCancel, CodeCancelled},
		{"deadline-plain", context.DeadlineExceeded, ClassTransient, CodeTransientExhausted},
		{"deadline-net", &net.DNSError{IsTimeout: true, Err: "i/o timeout"}, ClassTransient, CodeTransientExhausted},
		{"stall", errUpstreamStall, ClassTransient, CodeStalled},
		{"prefetch-reconnect", errPrefetchReconnect, ClassTransient, ""},
		{"rate-limit", errUpstreamRateLimited, ClassRateLimit, CodeRateLimited},
		{"content-changed", errContentChanged, ClassContentChanged, CodeContentChanged},
		{"digest-mismatch", errDigestMismatch, ClassContentChanged, CodeDigestMismatch},
		{"digest-text", errors.New("sha256 mismatch for file"), ClassContentChanged, CodeDigestMismatch},
		{"auth", errUpstreamAuth, ClassAuthPermanent, CodeAuthFailed},
		{"reset", syscall.ECONNRESET, ClassTransient, CodeTransientExhausted},
		{"unexpected-eof", io.ErrUnexpectedEOF, ClassTransient, CodeTransientExhausted},
		{"status-in-msg", errors.New("chunk status 404"), ClassHard, CodeNotFound},
		{"unknown", errors.New("weird failure"), ClassHard, CodeBadContent},
	}
	for _, c := range cases {
		got := classifyUpstream(c.err, 0)
		if got.Class != c.want || got.Code != c.code {
			t.Errorf("%s: classifyUpstream = %+v", c.name, got)
		}
	}
	// 显式 HTTP 状态优先于错误串
	got := classifyUpstream(errors.New("something"), 503)
	if got.Class != ClassRateLimit {
		t.Fatalf("status override = %+v", got)
	}
}

func TestClassifyUpstreamAuthRetry(t *testing.T) {
	if got := classifyUpstreamAuth(errUpstreamAuth, 0, true); got.Class != ClassAuthRetry {
		t.Fatalf("auth retry = %+v", got)
	}
	if got := classifyUpstreamAuth(nil, 401, true); got.Class != ClassAuthRetry {
		t.Fatalf("401 retry = %+v", got)
	}
	if got := classifyUpstreamAuth(nil, 0, false); got.Class != ClassOK {
		t.Fatalf("empty = %+v", got)
	}
}

func TestStatusError(t *testing.T) {
	// 200 视为成功，返回普通错误
	if err := statusError(200, nil, false); err == nil || ErrorCode(err) != "" {
		t.Fatalf("statusError(200) = %v", err)
	}
	// 429 带 Retry-After
	h := http.Header{"Retry-After": {"7"}}
	err := statusError(429, h, false)
	fe := &FailError{}
	if !errors.As(err, &fe) || fe.Code != CodeRateLimited || fe.Retry != 7*time.Second || fe.Class != ClassRateLimit {
		t.Fatalf("429 = %+v", fe)
	}
	// 401 保留 challenge 头，供换票
	h = http.Header{}
	h.Set("WWW-Authenticate", `Bearer realm="x",service="y"`)
	err = statusError(401, h, true)
	fe = &FailError{}
	if !errors.As(err, &fe) || fe.Code != CodeAuthFailed || fe.Class != ClassAuthRetry {
		t.Fatalf("401 retry = %+v", fe)
	}
	challenge := AuthChallengeOf(err)
	if challenge.Get("WWW-Authenticate") == "" {
		t.Fatalf("challenge lost: %+v", challenge)
	}
	// 403 永久失败
	err = statusError(403, nil, false)
	if errorCodeOf(t, err) != CodeForbidden {
		t.Fatalf("403 = %v", err)
	}
	// 404 硬失败
	err = statusError(404, nil, false)
	if errorCodeOf(t, err) != CodeNotFound {
		t.Fatalf("404 = %v", err)
	}
	// 500 瞬时
	err = statusError(500, nil, false)
	fe = &FailError{}
	if !errors.As(err, &fe) || fe.Class != ClassTransient {
		t.Fatalf("500 = %+v", fe)
	}
}

func errorCodeOf(t *testing.T, err error) string {
	t.Helper()
	return ErrorCode(err)
}

func TestAuthChallengeOfNonAuth(t *testing.T) {
	if got := AuthChallengeOf(nil); got != nil {
		t.Fatalf("nil = %v", got)
	}
	if got := AuthChallengeOf(errors.New("plain")); got != nil {
		t.Fatalf("plain = %v", got)
	}
}

func TestWrapClassified(t *testing.T) {
	if err := wrapClassified(nil, false); err != nil {
		t.Fatalf("nil = %v", err)
	}
	// 已是 FailError → 原样返回
	orig := fail(CodeNotFound, "x", ClassHard, nil)
	if got := wrapClassified(orig, false); got != orig {
		t.Fatal("FailError not passed through")
	}
	// 普通错误 → 包成带 code 的 FailError
	wrapped := wrapClassified(errors.New("chunk status 503"), false)
	if ErrorCode(wrapped) != CodeRateLimited || ClassOf(wrapped) != ClassRateLimit {
		t.Fatalf("wrapped = %+v", wrapped)
	}
	if !errors.Is(wrapped, wrapped.(*FailError).Cause) {
		t.Fatal("cause lost")
	}
	// 无法归类的错误按硬失败包装
	plain := errors.New("weird failure")
	if got := wrapClassified(plain, false); ErrorCode(got) != CodeBadContent || ClassOf(got) != ClassHard {
		t.Fatalf("unknown class = %v", got)
	}
}

func TestRecoverability(t *testing.T) {
	recoverable := []Class{ClassTransient, ClassRateLimit, ClassAuthRetry}
	for _, c := range recoverable {
		if !isRecoverable(c) {
			t.Errorf("isRecoverable(%v) = false", c)
		}
		if shouldAbandonImmediately(c) {
			t.Errorf("shouldAbandonImmediately(%v) = true", c)
		}
	}
	abandon := []Class{ClassHard, ClassAuthPermanent, ClassCancel}
	for _, c := range abandon {
		if isRecoverable(c) {
			t.Errorf("isRecoverable(%v) = true", c)
		}
		if !shouldAbandonImmediately(c) {
			t.Errorf("shouldAbandonImmediately(%v) = false", c)
		}
	}
}

func TestParseStatusFromErr(t *testing.T) {
	cases := map[string]int{
		"":                                 0,
		"chunk status 429":                 429,
		"upstream 503 Service Unavailable": 503,
		"status 404":                       404,
		"Range probe ...: 403 Forbidden":   403,
		"HTTP 401 Unauthorized":            401,
		"connection refused":               0,
		"chunk status 999":                 0,
		"weird 12345":                      0,
		"totally unrelated failure but mentions forbidden": 403,
	}
	for msg, want := range cases {
		var err error
		if msg != "" {
			err = errors.New(msg)
		}
		if got := parseStatusFromErr(err); got != want {
			t.Errorf("parseStatusFromErr(%q) = %d, want %d", msg, got, want)
		}
	}
}

func TestParseContentRangeTotal(t *testing.T) {
	cases := map[string]int64{
		"":                  -1,
		"bytes 0-0/100":     100,
		"bytes */0":         -1,
		"bytes 0-0/*":       -1,
		"garbage":           -1,
		"bytes 0-0/abc":     -1,
		"bytes 0-0/0":       -1,
		"bytes 0-0/-5":      -1,
		"bytes 0-0/1048576": 1048576,
	}
	for in, want := range cases {
		if got := parseContentRangeTotal(in); got != want {
			t.Errorf("parseContentRangeTotal(%q) = %d, want %d", in, got, want)
		}
	}
}

func TestParseStatusFromErrMore(t *testing.T) {
	cases := map[string]int{
		"upstream status nope": 0,
		"status 401":           401,
		"status abc 503":       503,
		"chunk status 302":     302,
	}
	for msg, want := range cases {
		if got := parseStatusFromErr(errors.New(msg)); got != want {
			t.Errorf("parseStatusFromErr(%q) = %d, want %d", msg, got, want)
		}
	}
}

func TestWrapClassifiedNestedFailError(t *testing.T) {
	orig := fail(CodeForbidden, "no", ClassAuthPermanent, nil)
	wrapped := fmt.Errorf("outer: %w", orig)
	got := wrapClassified(wrapped, true)
	var fe *FailError
	if !errors.As(got, &fe) || fe.Code != CodeForbidden {
		t.Fatalf("nested FailError = %v", got)
	}
}
