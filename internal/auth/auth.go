// Package auth implements user accounts, sessions and HTTP auth middleware.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/mattn/go-sqlite3"
)

const CookieName = "memories_session"

var (
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrEmailTaken         = errors.New("email already registered")
	ErrInvalidEmail       = errors.New("invalid email address")
	ErrWeakPassword       = errors.New("password must be at least 10 characters")
)

type User struct {
	ID      int64  `json:"id"`
	Email   string `json:"email"`
	IsAdmin bool   `json:"is_admin"`
}

type Service struct {
	DB  *sql.DB
	TTL time.Duration
	Now func() time.Time // overridable in tests
}

func New(db *sql.DB, ttl time.Duration) *Service {
	return &Service{DB: db, TTL: ttl, Now: time.Now}
}

func normalizeEmail(e string) (string, error) {
	e = strings.TrimSpace(e)
	a, err := mail.ParseAddress(e)
	if err != nil || a.Address != e {
		return "", ErrInvalidEmail
	}
	return strings.ToLower(e), nil
}

// Register creates a new user.
func (s *Service) Register(ctx context.Context, email, pw string) (User, error) {
	email, err := normalizeEmail(email)
	if err != nil {
		return User{}, err
	}
	if len([]rune(pw)) < 10 {
		return User{}, ErrWeakPassword
	}
	h, err := HashPassword(pw)
	if err != nil {
		return User{}, err
	}
	// The very first account becomes admin; decided atomically inside the INSERT.
	res, err := s.DB.ExecContext(ctx, `INSERT INTO users(email, pw_hash, created_at, is_admin)
		SELECT ?, ?, ?, NOT EXISTS (SELECT 1 FROM users)`, email, h, s.Now().Unix())
	if err != nil {
		var se sqlite3.Error
		if errors.As(err, &se) && se.ExtendedCode == sqlite3.ErrConstraintUnique {
			return User{}, ErrEmailTaken
		}
		return User{}, err
	}
	id, _ := res.LastInsertId()
	u := User{ID: id, Email: email}
	err = s.DB.QueryRowContext(ctx, `SELECT is_admin FROM users WHERE id=?`, id).Scan(&u.IsAdmin)
	return u, err
}

// Login verifies credentials and returns a new session token.
func (s *Service) Login(ctx context.Context, email, pw string) (User, string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var u User
	var hash string
	err := s.DB.QueryRowContext(ctx, `SELECT id, email, pw_hash, is_admin FROM users WHERE email=?`, email).
		Scan(&u.ID, &u.Email, &hash, &u.IsAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		// Burn comparable time so response timing doesn't reveal which emails exist.
		VerifyPassword(pw, dummyHash)
		return User{}, "", ErrInvalidCredentials
	}
	if err != nil {
		return User{}, "", err
	}
	ok, err := VerifyPassword(pw, hash)
	if err != nil {
		return User{}, "", err
	}
	if !ok {
		return User{}, "", ErrInvalidCredentials
	}
	tok, err := s.newSession(ctx, u.ID)
	return u, tok, err
}

var dummyHash, _ = HashPassword("dummy-password-for-timing")

func hashToken(tok string) []byte {
	h := sha256.Sum256([]byte(tok))
	return h[:]
}

func (s *Service) newSession(ctx context.Context, uid int64) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO sessions(token_hash, user_id, expires_at) VALUES (?,?,?)`,
		hashToken(tok), uid, s.Now().Add(s.TTL).Unix())
	return tok, err
}

// UserForToken resolves a session token; expired sessions are rejected and removed.
func (s *Service) UserForToken(ctx context.Context, tok string) (User, error) {
	var u User
	var exp int64
	err := s.DB.QueryRowContext(ctx, `SELECT u.id, u.email, u.is_admin, s.expires_at FROM sessions s
		JOIN users u ON u.id = s.user_id WHERE s.token_hash=?`, hashToken(tok)).Scan(&u.ID, &u.Email, &u.IsAdmin, &exp)
	if err != nil {
		return User{}, ErrInvalidCredentials
	}
	if s.Now().Unix() >= exp {
		s.Logout(ctx, tok)
		return User{}, ErrInvalidCredentials
	}
	return u, nil
}

func (s *Service) Logout(ctx context.Context, tok string) error {
	_, err := s.DB.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash=?`, hashToken(tok))
	return err
}

type ctxKey struct{}

// UserFrom returns the authenticated user stored by Require.
func UserFrom(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(ctxKey{}).(User)
	return u, ok
}

func WithUser(ctx context.Context, u User) context.Context {
	return context.WithValue(ctx, ctxKey{}, u)
}

// RequireAdmin is Require plus an admin check (403 for non-admins).
func (s *Service) RequireAdmin(next http.Handler) http.Handler {
	return s.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, _ := UserFrom(r.Context()); !u.IsAdmin {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"error":"admin only"}`))
			return
		}
		next.ServeHTTP(w, r)
	}))
}

// UserExists reports whether a user id exists.
func (s *Service) UserExists(ctx context.Context, id int64) (bool, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE id=?`, id).Scan(&n)
	return n > 0, err
}

// Require rejects requests without a valid session cookie.
func (s *Service) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(CookieName)
		var u User
		if err == nil {
			u, err = s.UserForToken(r.Context(), c.Value)
		}
		if err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		next.ServeHTTP(w, r.WithContext(WithUser(r.Context(), u)))
	})
}
