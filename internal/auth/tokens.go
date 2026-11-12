package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"
)

// API tokens let apps and scripts call the API without a browser session.
// They have the account's full access except admin actions, and stay valid
// while used at least once every TokenIdleLimit.
const (
	TokenPrefix    = "mem_"
	TokenIdleLimit = 90 * 24 * time.Hour
	// last_used_at is written at most this often per token (it's a display
	// value and the idle limit is 90 days, so minute precision is plenty).
	tokenTouchEvery  = time.Minute
	maxTokenName     = 100
	maxTokensPerUser = 200
)

var (
	ErrTokenNotFound = errors.New("token not found")
	ErrTokenName     = errors.New("token name must be 1-100 characters")
	ErrTooManyTokens = errors.New("too many tokens; revoke some first")
)

// Token is a token's public description (the secret is shown only once).
type Token struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // app | manual
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at"`
	ExpiresAt  int64  `json:"expires_at"` // if unused until then
}

// CreateToken issues a token for uid; kind is "app" or "manual".
func (s *Service) CreateToken(ctx context.Context, uid int64, name, kind string) (Token, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > maxTokenName {
		return Token{}, "", ErrTokenName
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM api_tokens WHERE user_id=?`, uid).Scan(&n); err != nil {
		return Token{}, "", err
	}
	if n >= maxTokensPerUser {
		return Token{}, "", ErrTooManyTokens
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return Token{}, "", err
	}
	secret := TokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	now := s.Now().Unix()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO api_tokens(user_id, name, kind, token_hash, created_at, last_used_at)
		VALUES (?,?,?,?,?,?)`, uid, name, kind, hashToken(secret), now, now)
	if err != nil {
		return Token{}, "", err
	}
	id, _ := res.LastInsertId()
	return Token{ID: id, Name: name, Kind: kind, CreatedAt: now, LastUsedAt: now,
		ExpiresAt: now + int64(TokenIdleLimit/time.Second)}, secret, nil
}

// ListTokens returns uid's tokens that are still valid, newest first.
func (s *Service) ListTokens(ctx context.Context, uid int64) ([]Token, error) {
	limit := int64(TokenIdleLimit / time.Second)
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, kind, created_at, last_used_at FROM api_tokens
		WHERE user_id=? AND last_used_at > ? ORDER BY created_at DESC, id DESC`, uid, s.Now().Unix()-limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		if err := rows.Scan(&t.ID, &t.Name, &t.Kind, &t.CreatedAt, &t.LastUsedAt); err != nil {
			return nil, err
		}
		t.ExpiresAt = t.LastUsedAt + limit
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken deletes one of uid's tokens.
func (s *Service) RevokeToken(ctx context.Context, uid, id int64) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM api_tokens WHERE id=? AND user_id=?`, id, uid)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTokenNotFound
	}
	return nil
}

// UserForAPIToken resolves a bearer token. Idle-expired tokens are removed.
func (s *Service) UserForAPIToken(ctx context.Context, secret string) (User, error) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return User{}, ErrInvalidCredentials
	}
	var u User
	var id, last int64
	err := s.DB.QueryRowContext(ctx, `SELECT t.id, t.last_used_at, u.id, u.email, u.is_admin FROM api_tokens t
		JOIN users u ON u.id = t.user_id WHERE t.token_hash=?`, hashToken(secret)).Scan(&id, &last, &u.ID, &u.Email, &u.IsAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrInvalidCredentials
	}
	if err != nil {
		return User{}, err
	}
	now := s.Now().Unix()
	if now-last >= int64(TokenIdleLimit/time.Second) {
		s.DB.ExecContext(ctx, `DELETE FROM api_tokens WHERE id=?`, id)
		return User{}, ErrInvalidCredentials
	}
	if now-last >= int64(tokenTouchEvery/time.Second) {
		s.DB.ExecContext(ctx, `UPDATE api_tokens SET last_used_at=? WHERE id=?`, now, id)
	}
	u.ViaToken = true
	return u, nil
}

// CheckPassword verifies email + password without starting a session.
func (s *Service) CheckPassword(ctx context.Context, email, pw string) (User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	var u User
	var hash string
	err := s.DB.QueryRowContext(ctx, `SELECT id, email, pw_hash, is_admin FROM users WHERE email=?`, email).
		Scan(&u.ID, &u.Email, &hash, &u.IsAdmin)
	if errors.Is(err, sql.ErrNoRows) {
		// Burn comparable time so response timing doesn't reveal which emails exist.
		VerifyPassword(pw, dummyHash)
		return User{}, ErrInvalidCredentials
	}
	if err != nil {
		return User{}, err
	}
	ok, err := VerifyPassword(pw, hash)
	if err != nil {
		return User{}, err
	}
	if !ok {
		return User{}, ErrInvalidCredentials
	}
	return u, nil
}

// ChangePassword sets a new password after checking the current one, then
// ends every session (this browser's too) and revokes every API token.
func (s *Service) ChangePassword(ctx context.Context, uid int64, current, next string) error {
	var email string
	if err := s.DB.QueryRowContext(ctx, `SELECT email FROM users WHERE id=?`, uid).Scan(&email); err != nil {
		return err
	}
	if _, err := s.CheckPassword(ctx, email, current); err != nil {
		return err
	}
	if len([]rune(next)) < 10 {
		return ErrWeakPassword
	}
	h, err := HashPassword(next)
	if err != nil {
		return err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{`UPDATE users SET pw_hash=? WHERE id=?`, `DELETE FROM sessions WHERE user_id=?`, `DELETE FROM api_tokens WHERE user_id=?`} {
		args := []any{uid}
		if strings.HasPrefix(q, "UPDATE") {
			args = []any{h, uid}
		}
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// bearer extracts "Authorization: Bearer <token>".
func bearer(h string) (string, bool) {
	const p = "Bearer "
	if len(h) > len(p) && strings.EqualFold(h[:len(p)], p) {
		return strings.TrimSpace(h[len(p):]), true
	}
	return "", false
}
