// Package servicetoken signs Plimsoll's short-lived token for the platform's
// other services.
package servicetoken

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// UserID is the user_id in Plimsoll's tokens. Nodes-manager lets this
// service identity use its capacity routes and nothing else.
const UserID = "plimsoll"

const ttl = 5 * time.Minute

// ErrNoSecret: without the signing secret there is no token to send.
var ErrNoSecret = errors.New("AUTH_JWT_ACCESS_SECRET is not configured")

// Source hands out tokens, reusing each until a minute before it expires.
type Source struct {
	secret []byte
	now    func() time.Time

	mu    sync.Mutex
	token string
	exp   time.Time
}

// New returns a source that signs with secret.
func New(secret string) *Source {
	return &Source{secret: []byte(strings.TrimSpace(secret)), now: time.Now}
}

// Token returns a valid token.
func (s *Source) Token() (string, error) {
	if len(s.secret) == 0 {
		return "", ErrNoSecret
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.token != "" && now.Before(s.exp.Add(-time.Minute)) {
		return s.token, nil
	}
	exp := now.Add(ttl)
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"user_id": UserID, "email": UserID + "@system.internal",
		"role": "service", "user_type": "service",
		"iat": now.Unix(), "exp": exp.Unix(),
	}).SignedString(s.secret)
	if err != nil {
		return "", err
	}
	s.token, s.exp = tok, exp
	return tok, nil
}
