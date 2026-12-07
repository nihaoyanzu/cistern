package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/nihaoyanzu/cistern/internal/store"
)

func newService(t *testing.T, dir string) *Service {
	t.Helper()
	st, err := store.Open("", dir)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc, err := New(st, dir)
	if err != nil {
		t.Fatalf("auth: %v", err)
	}
	return svc
}

func ctxT(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestLoginDefaultAdmin(t *testing.T) {
	svc := newService(t, t.TempDir())
	ctx := ctxT(t)

	token, err := svc.Login(ctx, "admin", "admin")
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if token == "" {
		t.Fatal("empty token")
	}
	if user, err := svc.Validate(token); err != nil || user != "admin" {
		t.Fatalf("validate = %q, %v", user, err)
	}

	if _, err := svc.Login(ctx, "admin", "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password err = %v, want ErrInvalidCredentials", err)
	}
	if _, err := svc.Login(ctx, "ghost", "admin"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user err = %v, want ErrInvalidCredentials", err)
	}
}

// 同一个 dataDir 必须复用同一个签名密钥：否则进程重启后所有会话失效，
// 多实例共享目录时也会互相踢下线。
func TestSecretPersistsAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	first := newService(t, dir)
	token, err := first.Login(ctxT(t), "admin", "admin")
	if err != nil {
		t.Fatal(err)
	}

	second := newService(t, dir)
	if _, err := second.Validate(token); err != nil {
		t.Fatalf("token from previous instance rejected: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "jwt_secret"))
	if err != nil {
		t.Fatalf("secret file: %v", err)
	}
	if len(raw) < 16 {
		t.Fatalf("secret too short: %d bytes", len(raw))
	}
	// 密钥文件不能是可读权限：签名密钥泄漏等同于任意伪造会话
	info, err := os.Stat(filepath.Join(dir, "jwt_secret"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("secret file mode %v allows group/other access", perm)
	}
}

func TestSecretFromEnv(t *testing.T) {
	t.Setenv("CISTERN_JWT_SECRET", "env-secret-value")
	dir := t.TempDir()
	svc := newService(t, dir)
	if string(svc.secret) != "env-secret-value" {
		t.Fatalf("secret = %q, want env value", svc.secret)
	}
	if _, err := os.Stat(filepath.Join(dir, "jwt_secret")); !os.IsNotExist(err) {
		t.Fatalf("env secret should not create file: %v", err)
	}

	t.Setenv("CISTERN_JWT_SECRET", "")
	t.Setenv("MIRRORHUB_JWT_SECRET", "legacy-secret")
	svc2 := newService(t, t.TempDir())
	if string(svc2.secret) != "legacy-secret" {
		t.Fatalf("legacy env secret = %q", svc2.secret)
	}
}

// 历史写入的 secret 文件带换行/空格，读回时必须归一化，否则重启后签名不一致。
func TestSecretFileNormalized(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "jwt_secret"), []byte("  abcdef0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := newService(t, dir)
	if string(svc.secret) != "abcdef0123456789" {
		t.Fatalf("secret = %q", svc.secret)
	}
}

// 太短的 secret 视为损坏，必须重新生成（不能拿 3 个字符当 HMAC 密钥）。
func TestSecretFileTooShortRegenerated(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "jwt_secret"), []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := newService(t, dir)
	if len(svc.secret) < 16 {
		t.Fatalf("secret not regenerated: %q", svc.secret)
	}
}

func TestValidateRejectsBadTokens(t *testing.T) {
	svc := newService(t, t.TempDir())
	ctx := ctxT(t)

	if _, err := svc.Validate(""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("empty token err = %v", err)
	}
	if _, err := svc.Validate("not-a-jwt"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("garbage token err = %v", err)
	}

	good, err := svc.Login(ctx, "admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	// 篡改任意一个字符都不能通过
	if _, err := svc.Validate(good + "x"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("tampered token err = %v", err)
	}

	// 用同一密钥但不同算法签名：必须拒绝（防 HS/RS 混淆类的算法替换）
	alt, err := jwt.NewWithClaims(jwt.SigningMethodHS512, claims{
		Username: "admin",
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}).SignedString(svc.secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Validate(alt); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("HS512 token accepted: err = %v", err)
	}

	// 过期 token
	expired, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		Username: "admin",
		RegisteredClaims: jwt.RegisteredClaims{
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-2 * time.Hour)),
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
		},
	}).SignedString(svc.secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Validate(expired); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expired token accepted: err = %v", err)
	}

	// 无 username 的合法签名 token 也不能当已登录
	anon, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}).SignedString(svc.secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Validate(anon); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("anonymous claims accepted: err = %v", err)
	}
}

func TestChangePassword(t *testing.T) {
	svc := newService(t, t.TempDir())
	ctx := ctxT(t)

	if err := svc.ChangePassword(ctx, "admin", "wrong", "newpass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong old password err = %v", err)
	}
	if err := svc.ChangePassword(ctx, "ghost", "admin", "newpass"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user err = %v", err)
	}

	if err := svc.ChangePassword(ctx, "admin", "admin", "newpass"); err != nil {
		t.Fatalf("change: %v", err)
	}
	if _, err := svc.Login(ctx, "admin", "admin"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password still works: %v", err)
	}
	if _, err := svc.Login(ctx, "admin", "newpass"); err != nil {
		t.Fatalf("new password rejected: %v", err)
	}
}

// 当前实现下 Logout 不做服务端失效（JWT 无状态），这里锁定已知行为：
// 调用后 token 仍然有效。若将来引入 token 黑名单/版本号，这个用例会失败并提醒改文档。
func TestLogoutDoesNotInvalidateToken(t *testing.T) {
	svc := newService(t, t.TempDir())
	ctx := ctxT(t)
	token, err := svc.Login(ctx, "admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	svc.Logout(token)
	if _, err := svc.Validate(token); err != nil {
		t.Fatalf("token invalidated by Logout: %v", err)
	}
}
