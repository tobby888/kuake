package quark

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Session is the on-disk login state. Cookie contains Quark's live session
// cookies and must be treated like a password.
type Session struct {
	Cookie   string    `json:"cookie"`
	Nickname string    `json:"nickname,omitempty"`
	SavedAt  time.Time `json:"saved_at"`
	// NativeAuth is issued by the official desktop client alongside its
	// __kuus/__uus cookies. It is secret session material just like Cookie.
	NativeAuth *NativeAuth `json:"native_auth,omitempty"`
}

// NativeAuth is the per-account material the official desktop renderer reads
// from chrome.account.getUserInfo() and attaches to first-party requests.
// It is only persisted for sessions established by the isolated official
// client on macOS or Windows; legacy web/CAS sessions leave it nil.
type NativeAuth struct {
	KPS   string `json:"kps_wg"`
	Sign  string `json:"sign_wg"`
	VCode string `json:"vcode"`
	// Device identity used for the renderer's dynamic `ut`/`mt` query
	// parameters. Persisting it keeps the same device across reconnects and
	// avoids being treated as a new device by the Drive gateway.
	UTDID   string `json:"utdid,omitempty"`
	UMID    string `json:"umid,omitempty"`
	Machine string `json:"machine,omitempty"`
	// Plain account/ticket/member fields are kept alongside the encrypted
	// kps_wg so the client can periodically refresh the short-lived __kuus
	// and __uus cookies without launching the official account manager.
	UID           string `json:"uid,omitempty"`
	ServiceTicket string `json:"service_ticket,omitempty"`
	MemberType    string `json:"member_type,omitempty"`
	// Independent is true when the material was derived by the in-process WSG
	// native protocol rather than exported from an installed official client.
	// Reloaded independent sessions must not lazily start that client.
	Independent bool `json:"independent,omitempty"`
}

// Complete reports whether all three renderer-injection headers are available
// and safe to put into an HTTP header.
func (a *NativeAuth) Complete() bool {
	if a == nil {
		return false
	}
	for _, value := range []string{a.KPS, a.Sign, a.VCode} {
		if value == "" || strings.ContainsAny(value, "\r\n\x00") {
			return false
		}
	}
	return true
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
	return SaveSessionWithNativeAuth(path, store, nickname, nil)
}

// SaveSessionWithNativeAuth writes a native-client session atomically with
// 0600 permissions. Legacy callers can keep using SaveSession.
func SaveSessionWithNativeAuth(path string, store *CookieStore, nickname string, native *NativeAuth) error {
	if path == "" {
		return errors.New("empty session path")
	}
	if store == nil || store.Header() == "" {
		return errors.New("refusing to save an empty session")
	}
	var savedNative *NativeAuth
	if native.Complete() {
		copy := *native
		savedNative = &copy
	}
	payload, err := json.MarshalIndent(Session{
		Cookie:     store.Header(),
		Nickname:   nickname,
		SavedAt:    time.Now().UTC(),
		NativeAuth: savedNative,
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
