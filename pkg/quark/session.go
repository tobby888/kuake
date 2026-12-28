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

// Session holds either desktop/web cookies or an Open API authorization.
// Both kinds of credentials must be treated like passwords.
type Session struct {
	Cookie   string    `json:"cookie,omitempty"`
	Nickname string    `json:"nickname,omitempty"`
	SavedAt  time.Time `json:"saved_at"`
	// NativeAuth is issued by the official desktop client alongside its
	// __kuus/__uus cookies. It is secret session material just like Cookie.
	NativeAuth *NativeAuth   `json:"native_auth,omitempty"`
	OAuth      *OAuthSession `json:"oauth,omitempty"`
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

func sessionDirWritable(dir string) bool {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".session-write-probe-*.tmp")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// ResolveSessionPath keeps the requested path when its directory is writable.
// A low-integrity terminal (for example a sandboxed desktop runner) may inherit
// read access to %APPDATA%\quarkdav but Windows mandatory integrity blocks
// creating files there. In that case use a per-user low-integrity temp path so
// cookie rotation remains persistent for the life of the sandbox session.
// QUARKDAV_SESSION_FALLBACK can pin an explicit writable fallback path.
func ResolveSessionPath(preferred string) string {
	if preferred == "" {
		return preferred
	}
	if sessionDirWritable(filepath.Dir(preferred)) {
		return preferred
	}
	candidates := make([]string, 0, 4)
	if explicit := strings.TrimSpace(os.Getenv("QUARKDAV_SESSION_FALLBACK")); explicit != "" {
		candidates = append(candidates, explicit)
	}
	if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
		candidates = append(candidates, filepath.Join(local, "Temp", "Low", "quarkdav", "session.json"))
	}
	if temp := strings.TrimSpace(os.TempDir()); temp != "" {
		candidates = append(candidates,
			filepath.Join(temp, "Low", "quarkdav", "session.json"),
			filepath.Join(temp, "quarkdav", "session.json"),
		)
	}
	seen := make(map[string]bool, len(candidates))
	for _, candidate := range candidates {
		clean := filepath.Clean(candidate)
		if seen[clean] || clean == preferred {
			continue
		}
		seen[clean] = true
		if sessionDirWritable(filepath.Dir(clean)) {
			// Seed the sandbox-private fallback once from an existing readable
			// session so switching terminals does not force another QR scan.
			if _, err := os.Stat(clean); errors.Is(err, os.ErrNotExist) {
				if data, readErr := os.ReadFile(preferred); readErr == nil {
					_ = os.WriteFile(clean, data, 0o600)
				}
			}
			return clean
		}
	}
	return preferred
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
	return writeSession(path, Session{
		Cookie:     store.Header(),
		Nickname:   nickname,
		NativeAuth: savedNative,
	})
}

// SaveSession persists the client's active credential type, including any
// tokens rotated since the client was constructed.
func (c *Client) SaveSession(path, nickname string) error {
	if !c.IsOAuth() {
		return SaveSessionWithNativeAuth(path, c.store, nickname, c.NativeAuth())
	}
	auth := c.oauth.snapshot()
	if !auth.valid() {
		return ErrAuthExpired
	}
	return writeSession(path, Session{Nickname: nickname, OAuth: &auth})
}

// SetSessionOnChange registers a callback for cookie or OAuth token rotation.
func (c *Client) SetSessionOnChange(save func()) {
	if !c.IsOAuth() {
		c.store.SetOnChange(save)
		return
	}
	c.oauth.mu.Lock()
	c.oauth.onChange = save
	c.oauth.mu.Unlock()
}

func writeSession(path string, session Session) error {
	if path == "" {
		return errors.New("empty session path")
	}
	session.SavedAt = time.Now().UTC()
	payload, err := json.MarshalIndent(session, "", "  ")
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
	if err := replaceSessionFile(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("replace session file: %w", err)
	}
	return nil
}

// replaceSessionFile atomically swaps the fully synced temporary file into
// place. Windows virus scanners, indexers and backup agents can briefly open a
// newly written credential file without delete sharing, so retry the rename
// instead of misreporting a transient sharing violation as bad permissions.
// If replacing in place still fails, move the old file aside first and restore
// it when installing the new file fails; both files are in the same directory.
func replaceSessionFile(tmpName, path string) error {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		if err := os.Rename(tmpName, path); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(time.Duration(attempt+1) * 25 * time.Millisecond)
	}
	backup := fmt.Sprintf("%s.backup-%d", path, time.Now().UnixNano())
	if err := os.Rename(path, backup); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			lastErr = err
		}
		return lastErr
	}
	if err := os.Rename(tmpName, path); err != nil {
		if restoreErr := os.Rename(backup, path); restoreErr != nil {
			return fmt.Errorf("%w (restore previous session: %v; preserved at %s)", err, restoreErr, backup)
		}
		return err
	}
	_ = os.Remove(backup)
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
	if s.OAuth != nil {
		if !s.OAuth.valid() || s.Cookie != "" || s.NativeAuth != nil {
			return nil, errors.New("invalid or mixed OAuth session")
		}
	} else if len(ParseCookieHeader(s.Cookie)) == 0 {
		return nil, errors.New("session file contains no cookies")
	}
	return &s, nil
}
