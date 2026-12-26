package quark

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Session is the on-disk login state. Cookie contains Quark's live session
// cookies and must be treated like a password.
type Session struct {
	Cookie   string    `json:"cookie"`
	Nickname string    `json:"nickname,omitempty"`
	SavedAt  time.Time `json:"saved_at"`
}

// DefaultSessionPath returns the per-user session location:
// <UserConfigDir>/quarkdav/session.json.
func DefaultSessionPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user config directory: %w", err)
	}
	return filepath.Join(dir, "quarkdav", "session.json"), nil
}

// SaveSession writes the current cookie store atomically with 0600 permissions.
func SaveSession(path string, store *CookieStore, nickname string) error {
	if path == "" {
		return errors.New("empty session path")
	}
	if store == nil || store.Header() == "" {
		return errors.New("refusing to save an empty session")
	}
	payload, err := json.MarshalIndent(Session{
		Cookie:   store.Header(),
		Nickname: nickname,
		SavedAt:  time.Now().UTC(),
	}, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create session directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".session-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary session file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(payload); err != nil {
		cleanup()
		return fmt.Errorf("write session: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync session: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close session: %w", err)
	}
	_ = os.Chmod(tmpName, 0o600)
	if err := os.Rename(tmpName, path); err != nil {
		// Windows can refuse to replace an existing file in some states. Retry
		// once after removing the old file. The window is tiny and the file is
		// only a local credential cache.
		if removeErr := os.Remove(path); removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
			if err2 := os.Rename(tmpName, path); err2 == nil {
				return nil
			}
		}
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace session file: %w", err)
	}
	return nil
}

// LoadSession reads a session file. It does not print or wrap cookie values in
// errors.
func LoadSession(path string) (*Session, error) {
	payload, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("session file not found at %s (run `quarkdav login` first)", path)
		}
		return nil, fmt.Errorf("read session file: %w", err)
	}
	var s Session
	if err := json.Unmarshal(payload, &s); err != nil {
		return nil, fmt.Errorf("parse session file: %w", err)
	}
	if len(ParseCookieHeader(s.Cookie)) == 0 {
		return nil, errors.New("session file contains no cookies")
	}
	return &s, nil
}
