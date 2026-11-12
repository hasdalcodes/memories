package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAPITokens(t *testing.T) {
	s := newSvc(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0)
	s.Now = func() time.Time { return now }
	admin, err := s.Register(ctx, "admin@example.com", "correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	other, _ := s.Register(ctx, "bob@example.com", "correct horse battery")

	tok, secret, err := s.CreateToken(ctx, admin.ID, "Phone", "app")
	if err != nil || !strings.HasPrefix(secret, TokenPrefix) || tok.ExpiresAt != now.Add(TokenIdleLimit).Unix() {
		t.Fatalf("create: %+v %q %v", tok, secret, err)
	}
	if _, _, err := s.CreateToken(ctx, admin.ID, "  ", "manual"); !errors.Is(err, ErrTokenName) {
		t.Fatalf("empty name: %v", err)
	}

	// Middleware: bearer works, admin routes refuse tokens, bad tokens get 401.
	ok := s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, _ := UserFrom(r.Context())
		w.Write([]byte(u.Email))
	}))
	adminOnly := s.RequireAdmin(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	call := func(h http.Handler, auth string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	if w := call(ok, "Bearer "+secret); w.Code != 200 || w.Body.String() != "admin@example.com" {
		t.Fatalf("bearer: %d %s", w.Code, w.Body)
	}
	if w := call(ok, "bearer "+secret); w.Code != 200 {
		t.Fatalf("lower-case scheme: %d", w.Code)
	}
	if w := call(adminOnly, "Bearer "+secret); w.Code != 403 {
		t.Fatalf("admin via token: %d", w.Code)
	}
	for _, bad := range []string{"Bearer mem_nope", "Bearer " + secret[len(TokenPrefix):], "Basic xyz"} {
		if w := call(ok, bad); w.Code != 401 {
			t.Fatalf("%q: %d", bad, w.Code)
		}
	}

	// last_used_at moves forward when used; idle tokens expire after 90 days.
	now = now.Add(80 * 24 * time.Hour)
	if w := call(ok, "Bearer "+secret); w.Code != 200 {
		t.Fatal("token should still work after 80 days")
	}
	list, _ := s.ListTokens(ctx, admin.ID)
	if len(list) != 1 || list[0].LastUsedAt != now.Unix() || list[0].ExpiresAt != now.Add(TokenIdleLimit).Unix() {
		t.Fatalf("list after use: %+v", list)
	}
	now = now.Add(TokenIdleLimit)
	if w := call(ok, "Bearer "+secret); w.Code != 401 {
		t.Fatal("idle token should expire")
	}
	if list, _ := s.ListTokens(ctx, admin.ID); len(list) != 0 {
		t.Fatalf("expired token still listed: %+v", list)
	}

	// Revoke: only the owner can.
	tok2, secret2, _ := s.CreateToken(ctx, admin.ID, "Script", "manual")
	if err := s.RevokeToken(ctx, other.ID, tok2.ID); !errors.Is(err, ErrTokenNotFound) {
		t.Fatalf("revoke by other user: %v", err)
	}
	if err := s.RevokeToken(ctx, admin.ID, tok2.ID); err != nil {
		t.Fatal(err)
	}
	if w := call(ok, "Bearer "+secret2); w.Code != 401 {
		t.Fatal("revoked token still works")
	}
}

func TestChangePasswordEndsEverything(t *testing.T) {
	s := newSvc(t)
	ctx := context.Background()
	u, _ := s.Register(ctx, "a@example.com", "correct horse battery")
	_, sess, _ := s.Login(ctx, "a@example.com", "correct horse battery")
	_, secret, _ := s.CreateToken(ctx, u.ID, "Phone", "app")

	if err := s.ChangePassword(ctx, u.ID, "wrong password!!", "another long password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong current password: %v", err)
	}
	if err := s.ChangePassword(ctx, u.ID, "correct horse battery", "short"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("weak: %v", err)
	}
	if _, err := s.UserForToken(ctx, sess); err != nil {
		t.Fatal("failed attempts must not end sessions")
	}
	if err := s.ChangePassword(ctx, u.ID, "correct horse battery", "another long password"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UserForToken(ctx, sess); err == nil {
		t.Fatal("session survived password change")
	}
	if _, err := s.UserForAPIToken(ctx, secret); err == nil {
		t.Fatal("token survived password change")
	}
	if _, _, err := s.Login(ctx, "a@example.com", "correct horse battery"); err == nil {
		t.Fatal("old password still works")
	}
	if _, _, err := s.Login(ctx, "a@example.com", "another long password"); err != nil {
		t.Fatal(err)
	}
}
