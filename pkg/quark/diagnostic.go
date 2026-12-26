package quark

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SaveLoginDiagnostic persists the sanitized, structure-only diagnostic from
// a failed native login so a terminal's line truncation cannot hide it. The
// caller must only pass LoginError.Message built by nativeCookieDiagnostic
// and nativeAccountDiagnostic; cookie/token/ticket values never belong here.
func SaveLoginDiagnostic(message string) (string, error) {
	message = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, message))
	if message == "" {
		return "", fmt.Errorf("empty login diagnostic")
	}
	if len(message) > 8192 {
		message = message[:8192]
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate config directory: %w", err)
	}
	dir = filepath.Join(dir, "quarkdav")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create diagnostic directory: %w", err)
	}
	path := filepath.Join(dir, "last-login-diagnostic.txt")
	payload := []byte(message + "\n")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		return "", fmt.Errorf("write login diagnostic: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return "", fmt.Errorf("protect login diagnostic: %w", err)
	}
	return path, nil
}
