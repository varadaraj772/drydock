// Package auth provides password hashing, session cookies and login rate
// limiting for the Drydock dashboard.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/varadaraj772/drydock/internal/db"
)

// CookieName is the dashboard session cookie.
const CookieName = "drydock_session"

// ErrUnauthorized is returned when no valid session is present.
var ErrUnauthorized = errors.New("auth: unauthorized")

// HashPassword hashes a password with bcrypt cost 12.
func HashPassword(password string) (string, error) {
	if len(password) < 8 {
		return "", errors.New("auth: password must be at least 8 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	if err != nil {
		return "", fmt.Errorf("auth: hash password: %w", err)
	}
	return string(hash), nil
}

// CheckPassword verifies a password hash.
func CheckPassword(hash, password string) bool {
	if hash == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}

// TokenHash returns the stored SHA-256 digest of a session token.
func TokenHash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Sessions creates and resolves dashboard sessions.
type Sessions struct {
	DB       *db.DB
	TTL      time.Duration
	ForceTLS bool
}

// NewSessions builds a session service with a seven day lifetime.
func NewSessions(database *db.DB) *Sessions {
	return &Sessions{DB: database, TTL: 7 * 24 * time.Hour}
}

// Create issues a new session cookie value and persists its hash.
func (s *Sessions) Create(ctx context.Context, w http.ResponseWriter, r *http.Request, userID string) error {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return fmt.Errorf("auth: generate session: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(tokenBytes)
	ttl := s.TTL
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	if _, err := s.DB.CreateSession(ctx, userID, TokenHash(token), time.Now().Add(ttl)); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.secure(r),
		MaxAge:   int(ttl.Seconds()),
	})
	return nil
}

// Destroy removes the current session and cookie.
func (s *Sessions) Destroy(ctx context.Context, w http.ResponseWriter, r *http.Request) error {
	cookie, err := r.Cookie(CookieName)
	if err == nil && cookie.Value != "" {
		_ = s.DB.DeleteSession(ctx, TokenHash(cookie.Value))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.secure(r),
		MaxAge:   -1,
	})
	return nil
}

// User resolves the authenticated user or ErrUnauthorized.
func (s *Sessions) User(ctx context.Context, r *http.Request) (*db.User, error) {
	cookie, err := r.Cookie(CookieName)
	if err != nil || cookie.Value == "" {
		return nil, ErrUnauthorized
	}
	user, err := s.DB.GetSessionUser(ctx, TokenHash(cookie.Value))
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return nil, ErrUnauthorized
		}
		return nil, err
	}
	return user, nil
}

func (s *Sessions) secure(r *http.Request) bool {
	if s.ForceTLS || r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// ClientIP extracts the caller address, trusting forwarded headers only from a
// loopback proxy such as Caddy.
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if forwarded := r.Header.Get("X-Forwarded-For"); forwarded != "" {
			first, _, _ := strings.Cut(forwarded, ",")
			if parsed := net.ParseIP(strings.TrimSpace(first)); parsed != nil {
				return parsed.String()
			}
		}
	}
	return host
}

// RateLimiter is a small fixed-window failure counter for login attempts.
type RateLimiter struct {
	mu       sync.Mutex
	attempts map[string]*attempt
	max      int
	window   time.Duration
	now      func() time.Time
}

type attempt struct {
	count int
	first time.Time
}

// NewRateLimiter allows max failures per window.
func NewRateLimiter(max int, window time.Duration) *RateLimiter {
	if max <= 0 {
		max = 5
	}
	if window <= 0 {
		window = 15 * time.Minute
	}
	return &RateLimiter{attempts: make(map[string]*attempt), max: max, window: window, now: time.Now}
}

// Allow reports whether a login attempt may proceed.
func (r *RateLimiter) Allow(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.attempts[key]
	if !ok {
		return true
	}
	if r.now().Sub(a.first) > r.window {
		delete(r.attempts, key)
		return true
	}
	return a.count < r.max
}

// Fail records a failed attempt.
func (r *RateLimiter) Fail(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.attempts) > 10000 {
		now := r.now()
		for k, entry := range r.attempts {
			if now.Sub(entry.first) > r.window {
				delete(r.attempts, k)
			}
		}
	}
	a, ok := r.attempts[key]
	if !ok || r.now().Sub(a.first) > r.window {
		r.attempts[key] = &attempt{count: 1, first: r.now()}
		return
	}
	a.count++
}

// Reset clears attempts after a successful login.
func (r *RateLimiter) Reset(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.attempts, key)
}

// RetryAfter returns seconds until the window resets.
func (r *RateLimiter) RetryAfter(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, ok := r.attempts[key]
	if !ok {
		return 0
	}
	left := r.window - r.now().Sub(a.first)
	if left < 0 {
		return 0
	}
	return int(left.Seconds())
}

// LoginKey builds the rate limit key.
func LoginKey(r *http.Request, email string) string {
	return ClientIP(r) + "|" + strings.ToLower(strings.TrimSpace(email))
}
