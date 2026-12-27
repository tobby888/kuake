package quark

import (
	"net/http"
	"strings"
	"sync"
	"time"
)

// CookieStore is a deliberately small, flat cookie jar. Quark's web endpoints
// set session cookies on several sibling hosts (uop.quark.cn, pan.quark.cn and
// drive-pc.quark.cn); the server accepts the merged name=value pairs on every
// API call. A browser-style domain jar is therefore unnecessary, and a flat
// store also works for Set-Cookie headers received on 302 responses.
//
// CookieStore is safe for concurrent use. It never writes cookie values to a
// log or error message.
type CookieStore struct {
	mu       sync.RWMutex
	values   map[string]string
	order    []string
	onChange func()
}

// NewCookieStore creates a store, optionally seeded from a raw "Cookie:" header
// value (the "Cookie:" prefix and surrounding quotes are accepted and removed).
func NewCookieStore(raw string) *CookieStore {
	s := &CookieStore{values: make(map[string]string)}
	s.MergeHeader(raw)
	return s
}

// ParseCookieHeader parses a raw Cookie header. It is intentionally forgiving:
// whitespace, a leading "Cookie:" and duplicated names are handled, with the
// last value winning.
func ParseCookieHeader(raw string) [][2]string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = strings.TrimSpace(raw[1 : len(raw)-1])
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "cookie:") {
		raw = strings.TrimSpace(raw[len("cookie:"):])
	}
	var out [][2]string
	for _, part := range strings.Split(raw, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, value, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" || strings.HasPrefix(name, "$") {
			continue
		}
		out = append(out, [2]string{name, strings.TrimSpace(value)})
	}
	return out
}

// MergeHeader imports name=value pairs from a raw Cookie header.
func (s *CookieStore) MergeHeader(raw string) bool {
	pairs := ParseCookieHeader(raw)
	if len(pairs) == 0 {
		return false
	}
	s.mu.Lock()
	changed := false
	for _, kv := range pairs {
		if s.values[kv[0]] == kv[1] {
			continue
		}
		if _, exists := s.values[kv[0]]; !exists {
			s.order = append(s.order, kv[0])
		}
		s.values[kv[0]] = kv[1]
		changed = true
	}
	s.mu.Unlock()
	if changed {
		s.fireChange()
	}
	return changed
}

// UpdateFromResponse merges every Set-Cookie header on resp. Expired cookies
// and cookies explicitly cleared with Max-Age=0/negative are deleted.
func (s *CookieStore) UpdateFromResponse(resp *http.Response) bool {
	if resp == nil {
		return false
	}
	changed := s.updateCookies(resp.Cookies(), time.Now())
	if changed {
		s.fireChange()
	}
	return changed
}

func (s *CookieStore) updateCookies(cookies []*http.Cookie, now time.Time) bool {
	if len(cookies) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		expired := c.MaxAge < 0 || (!c.Expires.IsZero() && !c.Expires.After(now))
		if expired || c.Value == "" {
			if _, exists := s.values[c.Name]; exists {
				delete(s.values, c.Name)
				for i, name := range s.order {
					if name == c.Name {
						s.order = append(s.order[:i], s.order[i+1:]...)
						break
					}
				}
				changed = true
			}
			continue
		}
		if s.values[c.Name] == c.Value {
			continue
		}
		if _, exists := s.values[c.Name]; !exists {
			s.order = append(s.order, c.Name)
		}
		s.values[c.Name] = c.Value
		changed = true
	}
	return changed
}

// Header returns the value for an HTTP Cookie request header.
func (s *CookieStore) Header() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.order) == 0 {
		return ""
	}
	parts := make([]string, 0, len(s.order))
	for _, name := range s.order {
		parts = append(parts, name+"="+s.values[name])
	}
	return strings.Join(parts, "; ")
}

// Get returns the value of one cookie.
func (s *CookieStore) Get(name string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.values[name]
}

// Names returns the cookie names currently held, without any values.
func (s *CookieStore) Names() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]string(nil), s.order...)
}

// HasAuthCookie reports whether at least one Quark login cookie is present.
func (s *CookieStore) HasAuthCookie() bool {
	for _, name := range []string{"__puus", "__pus", "ctoken", "__kuus", "__uus"} {
		if s.Get(name) != "" {
			return true
		}
	}
	return false
}

// SetOnChange registers a callback invoked after any change, with no lock held.
// Saving the rotated cookie from this callback keeps long-running mounts fresh.
func (s *CookieStore) SetOnChange(fn func()) {
	s.mu.Lock()
	s.onChange = fn
	s.mu.Unlock()
}

func (s *CookieStore) fireChange() {
	s.mu.RLock()
	fn := s.onChange
	s.mu.RUnlock()
	if fn != nil {
		fn()
	}
}
