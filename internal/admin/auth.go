package admin

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	cookieName = "butterbox_admin"
	sessionTTL = 12 * time.Hour
	maxSession = 256

	maxFailures  = 5
	failureWin   = time.Minute
	lockDuration = time.Minute
	maxTracked   = 1024
)

// passwordMatches compares in constant time. Hashing first hides the length.
func passwordMatches(want, got string) bool {
	a, b := sha256.Sum256([]byte(want)), sha256.Sum256([]byte(got))
	return subtle.ConstantTimeCompare(a[:], b[:]) == 1
}

// sessions are in memory and independent of Pi Web's sessions and of the MCP
// bearer token. A restart signs everyone out.
type sessions struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]time.Time
}

func newSessions(now func() time.Time) *sessions {
	return &sessions{now: now, m: map[string]time.Time{}}
}

func (s *sessions) create() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("admin: no randomness: " + err.Error())
	}
	token := base64.RawURLEncoding.EncodeToString(buf)

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, exp := range s.m {
		if !exp.After(now) {
			delete(s.m, k)
		}
	}
	for len(s.m) >= maxSession {
		for k := range s.m {
			delete(s.m, k)
			break
		}
	}
	s.m[token] = now.Add(sessionTTL)
	return token
}

func (s *sessions) valid(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.m[token]
	if !ok {
		return false
	}
	if !exp.After(s.now()) {
		delete(s.m, token)
		return false
	}
	return true
}

func (s *sessions) revoke(token string) {
	s.mu.Lock()
	delete(s.m, token)
	s.mu.Unlock()
}

// limiter slows password guessing per client address. Behind a proxy all
// clients may share an address, so the lock is short.
type limiter struct {
	mu  sync.Mutex
	now func() time.Time
	m   map[string]*attempts
}

type attempts struct {
	count int
	first time.Time
	until time.Time
}

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, m: map[string]*attempts{}}
}

// allowed reports whether the client may try a password now.
func (l *limiter) allowed(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.m[key]
	return a == nil || !l.now().Before(a.until)
}

func (l *limiter) failure(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if len(l.m) >= maxTracked {
		for k, a := range l.m {
			if now.After(a.until) && now.Sub(a.first) > failureWin {
				delete(l.m, k)
			}
		}
		if len(l.m) >= maxTracked {
			return
		}
	}
	a := l.m[key]
	if a == nil || now.Sub(a.first) > failureWin {
		a = &attempts{first: now}
		l.m[key] = a
	}
	a.count++
	if a.count >= maxFailures {
		a.until = now.Add(lockDuration)
		a.count = 0
		a.first = now
	}
}

func (l *limiter) success(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// sameOrigin rejects cross-site form posts. A request without an Origin
// header is allowed: the session cookie is SameSite=Strict, so such a request
// from another site would carry no cookie.
func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if u.Host == r.Host {
		return true
	}
	fwd, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Host"), ",")
	return fwd != "" && u.Host == strings.TrimSpace(fwd)
}

func isSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	proto, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Proto"), ",")
	return strings.EqualFold(strings.TrimSpace(proto), "https")
}
