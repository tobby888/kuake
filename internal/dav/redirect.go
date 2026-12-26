package dav

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// DownloadMode selects how WebDAV GET/HEAD responses deliver file content.
type DownloadMode int

const (
	// DownloadRelay streams bytes from Quark's CDN through this server. It is
	// the zero value and the default.
	DownloadRelay DownloadMode = iota
	// DownloadRedirect answers GET/HEAD for non-empty files with HTTP 302 and
	// a Location pointing at Quark's signed CDN URL, so the client fetches the
	// bytes directly from the CDN.
	DownloadRedirect
)

func (m DownloadMode) String() string {
	switch m {
	case DownloadRelay:
		return "relay"
	case DownloadRedirect:
		return "redirect"
	default:
		return fmt.Sprintf("DownloadMode(%d)", int(m))
	}
}

// ParseDownloadMode accepts the CLI spellings for the two delivery modes.
// An empty value selects the default relay mode.
func ParseDownloadMode(raw string) (DownloadMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "relay", "proxy", "中转":
		return DownloadRelay, nil
	case "redirect", "redirect302", "302", "重定向":
		return DownloadRedirect, nil
	default:
		return DownloadRelay, fmt.Errorf("unknown download mode %q: use relay or redirect (302)", raw)
	}
}

// writeDownloadRedirectError reports a failed redirect preflight with the same
// status mapping and message shape as relayed downloads. It deliberately logs
// only method, path and error, never the resolved URL.
func writeDownloadRedirectError(w http.ResponseWriter, r *http.Request, err error, logf func(string, ...any)) {
	status, message := downloadErrorResponse(err)
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = fmt.Fprintln(w, message)
	}
	if !errors.Is(err, context.Canceled) {
		logf("[dav] error %s %s: %v", r.Method, r.URL.Path, err)
	}
}

// withDownloadRedirect implements DownloadRedirect for GET and HEAD. Only
// non-empty regular files are redirected. Directories, empty files and
// missing paths fall through to the normal WebDAV handler so their status
// codes stay identical to relay mode. Internal COPY operations never reach
// this middleware because they read through FileSystem.OpenFile directly and
// therefore keep using the relay reader.
//
// The signed URL is sent to the client on purpose in this mode. It is a
// bearer-like credential bound to the account and must not be cached by
// intermediaries; the response is marked no-store and the access log records
// only the WebDAV path and the 302 status.
func withDownloadRedirect(next http.Handler, fs *FileSystem, logf func(string, ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		clean, segs := cleanRemotePath(r.URL.Path)
		if len(segs) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		item, _, err := fs.resolveSegments(r.Context(), segs)
		if err != nil {
			writeDownloadRedirectError(w, r, mapQuarkError("open", clean, err), logf)
			return
		}
		if item.IsDir() || item.Size <= 0 {
			next.ServeHTTP(w, r)
			return
		}
		location, err := fs.client.ResolveDownloadURL(r.Context(), item.FID)
		if err != nil {
			writeDownloadRedirectError(w, r, mapQuarkError("open", clean, err), logf)
			return
		}
		h := w.Header()
		h.Set("Location", location)
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		w.WriteHeader(http.StatusFound)
	})
}
