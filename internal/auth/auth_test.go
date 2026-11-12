package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"memories/internal/db"
)

func newSvc(t *testing.T) *Service {
	t.Helper()
	d, err := db.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return New(d, time.Hour)
}

func TestPasswordRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := VerifyPassword("correct horse battery", h); !ok {
		t.Fatal("expected match")
	}
	if ok, _ := VerifyPassword("wrong password!!", h); ok {
		t.Fatal("expected mismatch")
	}
	if _, err := VerifyPassword("x", "$bcrypt$nope"); err == nil {
		t.Fatal("expected malformed error")
	}
}

func TestRegisterValidation(t *testing.T) {
	s := newSvc(t)
	ctx := context.Background()
	cases := []struct {
		email, pw string
		want      error
	}{
		{"not-an-email", "longenough1", ErrInvalidEmail},
		{"Bob <bob@x.io>", "longenough1", ErrInvalidEmail},
		{"a@b.io", "short", ErrWeakPassword},
	}
	for _, c := range cases {
		if _, err := s.Register(ctx, c.email, c.pw); !errors.Is(err, c.want) {
			t.Errorf("Register(%q): got %v want %v", c.email, err, c.want)
		}
	}
	first, err := s.Register(ctx, "A@B.io", "longenough1")
	if err != nil || !first.IsAdmin {
		t.Fatalf("first user must be admin: %+v %v", first, err)
	}
	second, err := s.Register(ctx, "c@d.io", "longenough1")
	if err != nil || second.IsAdmin {
		t.Fatalf("second user must not be admin: %+v %v", second, err)
	}
	if _, err := s.Register(ctx, "a@b.io", "longenough2"); !errors.Is(err, ErrEmailTaken) {
		t.Fatalf("duplicate (case-insensitive) email: got %v", err)
	}
}

func TestLoginSessionLifecycle(t *testing.T) {
	s := newSvc(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	s.Now = func() time.Time { return now }

	if _, err := s.Register(ctx, "me@x.io", "longenough1"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Login(ctx, "me@x.io", "wrongpassword"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong pw: %v", err)
	}
	if _, _, err := s.Login(ctx, "nobody@x.io", "longenough1"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user: %v", err)
	}
	u, tok, err := s.Login(ctx, " ME@x.io ", "longenough1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.UserForToken(ctx, tok)
	if err != nil || got.ID != u.ID {
		t.Fatalf("UserForToken: %v %v", got, err)
	}

	// Token is stored hashed, never in plaintext.
	var n int
	s.DB.QueryRow(`SELECT count(*) FROM sessions WHERE token_hash=?`, tok).Scan(&n)
	if n != 0 {
		t.Fatal("raw token found in DB")
	}

	now = now.Add(2 * time.Hour) // past TTL
	if _, err := s.UserForToken(ctx, tok); err == nil {
		t.Fatal("expired session accepted")
	}
	s.DB.QueryRow(`SELECT count(*) FROM sessions`).Scan(&n)
	if n != 0 {
		t.Fatal("expired session not removed")
	}
}

func TestRequireMiddleware(t *testing.T) {
	s := newSvc(t)
	ctx := context.Background()
	s.Register(ctx, "me@x.io", "longenough1")
	_, tok, _ := s.Login(ctx, "me@x.io", "longenough1")

	h := s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, ok := UserFrom(r.Context())
		if !ok || u.Email != "me@x.io" {
			t.Error("user not in context")
		}
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no cookie: %d", rec.Code)
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: "bogus"})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("bad cookie: %d", rec.Code)
	}

	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: tok})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("good cookie: %d", rec.Code)
	}
}
