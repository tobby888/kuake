package dav

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kuake/quarkdav/pkg/quark"
	"golang.org/x/net/webdav"
)

// ServerOptions configures the HTTP WebDAV handler. If Username is non-empty,
// HTTP Basic authentication is required with Username/Password.
type ServerOptions struct {
	Username string
	Password string
	Logger   *log.Logger
	// DownloadMode selects relay (zero value, stream bytes through this
	// server) or redirect (answer GET/HEAD with 302 to Quark's signed CDN URL).
	DownloadMode DownloadMode
}

// NewHandler builds the WebDAV HTTP handler. It wraps x/net/webdav with:
//   - peer checks for loopback and private networks;
//   - metadata-only library scans and byte-range streaming;
//   - optional HTTP Basic authentication;
//   - PUT body tracking so a truncated upload is never published;
//   - rewriting x/net/webdav's PUT failure status 405 to 502;
//   - optional compact access/error logging.
func NewHandler(fs *FileSystem, opts ServerOptions) http.Handler {
	logf := func(format string, args ...any) {}
	if opts.Logger != nil {
		logger := opts.Logger
		logf = func(format string, args ...any) { logger.Printf(format, args...) }
	}
	core := &webdav.Handler{
		FileSystem: fs,
		LockSystem: webdav.NewMemLS(),
		Logger: func(r *http.Request, err error) {
			if err == nil || errors.Is(err, context.Canceled) {
				return
			}
			logf("[dav] error %s %s: %v", r.Method, r.URL.Path, err)
		},
	}
	h := withRequestState(core)
	h = withDownloadResponse(h, logf)
	if opts.DownloadMode == DownloadRedirect {
		h = withDownloadRedirect(h, fs, logf)
	}
	if fs.client.IsOAuth() {
		h = withOAuthGuard(h, fs, opts.DownloadMode)
	}
	if fs.readOnly {
		h = withReadOnlyGuard(h)
	}
	if opts.Username != "" || opts.Password != "" {
		h = withBasicAuth(h, opts.Username, opts.Password)
	}
	return withPrivatePeers(withAccessLog(h, logf))
}

const maxMediaRanges = 200

// Some patched Go toolchains compile modules targeting pre-1.26 Go with a
// one-range compatibility default. ServeContent then silently turns even a
// two-part media probe into a full-file GET. Restore its bounded modern
// default only for those builds, respecting an explicit operator setting.
// A go.mod directive would break builds with older supported toolchains.
func init() {
	const key = "httpservecontentmaxranges="
	env := os.Getenv("GODEBUG")
	info, ok := debug.ReadBuildInfo()
	if !ok || strings.Contains(","+env, ","+key) {
		return
	}
	for _, setting := range info.Settings {
		if setting.Key == "DefaultGODEBUG" && strings.Contains(","+setting.Value+",", ","+key+"1,") {
			if env != "" {
				env += ","
			}
			_ = os.Setenv("GODEBUG", env+key+strconv.Itoa(maxMediaRanges))
			return
		}
	}
}

type streamStateKey struct{}

// streamState is created per GET/HEAD request. FileSystem.OpenFile and
// remoteFile.Read report upstream failures here so the middleware can replace
// a not-yet-committed 200/206 response with a truthful error status.
type streamState struct {
	header        http.Header
	size          int64
	ranges        []string
	mediaSeek     bool
	rollingClient bool
	single        bool
	partial       atomic.Bool
	received      atomic.Bool

	mu      sync.Mutex
	openErr error
	readErr error
}

// Range units are case insensitive. ServeContent requires lowercase bytes=
// and treats an empty range list as a full download and -0 as a reversed
// Content-Range. Drop empty/zero-length members and let ServeContent reject
// an entirely empty request after checking HTTP preconditions.
func normalizeRanges(r *http.Request) (*http.Request, []string) {
	raw := r.Header.Get("Range")
	unit, value, ok := strings.Cut(raw, "=")
	if !ok || !strings.EqualFold(unit, "bytes") {
		return r, nil
	}
	// Reject oversized lists with 416 instead of falling back to a download.
	if strings.Count(value, ",") >= maxMediaRanges {
		value = "-"
	}
	parts := strings.Split(value, ",")
	spans := parts[:0]
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if suffix, ok := strings.CutPrefix(part, "-"); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(suffix), 10, 64); err == nil && n == 0 {
				continue
			}
		}
		spans = append(spans, part)
	}
	if len(spans) == 0 {
		spans = []string{"-"}
	}
	if normalized := "bytes=" + strings.Join(spans, ","); normalized != raw {
		r = r.Clone(r.Context())
		r.Header.Set("Range", normalized)
	}
	return r, spans
}

// ServeContent validates the ranges and evaluates If-Range before sending
// 206. A stale If-Range instead produces an unrestricted 200. Only the file
// reader advances this queue, in the same order as ServeContent's parts.
func (s *streamState) nextReadLimit() int64 {
	for s.partial.Load() && len(s.ranges) > 0 {
		span := s.ranges[0]
		s.ranges = s.ranges[1:]
		first, last, ok := strings.Cut(span, "-")
		if !ok {
			continue
		}
		if first == "" {
			return s.size // suffix
		}
		start, _ := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
		if start >= s.size {
			continue // unsatisfiable part omitted by ServeContent
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(last), 10, 64); err == nil && n < s.size {
			return n + 1
		}
		return s.size // open-ended or clamped
	}
	return -1
}

func (s *streamState) setOpenError(err error) {
	s.mu.Lock()
	if s.openErr == nil {
		s.openErr = err
	}
	s.mu.Unlock()
}

func (s *streamState) setReadError(err error) {
	s.mu.Lock()
	if s.readErr == nil {
		s.readErr = err
	}
	s.mu.Unlock()
}

func (s *streamState) hasOpenError() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.openErr != nil
}

// failure returns the first fatal upstream error and whether it came from
// OpenFile (which x/net/webdav already logged through its Logger hook).
func (s *streamState) failure() (err error, fromOpen bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.openErr != nil {
		return s.openErr, true
	}
	return s.readErr, false
}

// deferredResponseWriter holds back the status line until the first non-empty
// body write. net/http's ServeContent writes the status before copying and
// ignores the copy error, which previously turned an immediate upstream
// failure into "206 (0 bytes)". If the handler returns without writing a byte,
// the middleware can still emit a proper error response instead.
type deferredResponseWriter struct {
	http.ResponseWriter
	status    int
	committed bool
	state     *streamState
	preamble  []byte
}

func (w *deferredResponseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
		if code == http.StatusPartialContent {
			w.state.partial.Store(true)
		} else if code == http.StatusRequestedRangeNotSatisfiable {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", w.state.size))
		}
	}
}

func (w *deferredResponseWriter) Write(p []byte) (int, error) {
	if !w.committed {
		// x/net/webdav answers an OpenFile error by writing its generic
		// status text ("Not Found") through this writer. Swallow that body
		// while an upstream open error is recorded: the middleware will emit
		// the real status and tip once the handler returns.
		if w.state != nil && w.status >= 400 && w.state.hasOpenError() {
			return len(p), nil
		}
		// For multipart/byteranges, ServeContent emits the first MIME header
		// before opening the upstream stream. Hold it until the first media
		// byte so a failed download can still become a real 403/502.
		if w.status == http.StatusPartialContent && !w.state.received.Load() && len(w.preamble)+len(p) <= 4096 {
			w.preamble = append(w.preamble, p...)
			return len(p), nil
		}
		code := w.status
		if code == 0 {
			code = http.StatusOK
		}
		w.ResponseWriter.WriteHeader(code)
		w.committed = true
		if len(w.preamble) > 0 {
			if _, err := w.ResponseWriter.Write(w.preamble); err != nil {
				return 0, err
			}
		}
		// A short first read can otherwise sit in net/http's output
		// buffer until the next CDN packet or range arrives.
		if w.state.single && (code == http.StatusPartialContent && w.state.mediaSeek || code == http.StatusOK && w.state.rollingClient) {
			n, err := w.ResponseWriter.Write(p)
			if err == nil {
				_ = http.NewResponseController(w.ResponseWriter).Flush()
			}
			return n, err
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *deferredResponseWriter) commit() {
	if w.committed || w.status == 0 {
		return
	}
	w.ResponseWriter.WriteHeader(w.status)
	w.committed = true
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *deferredResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func downloadErrorResponse(err error) (status int, message string) {
	switch {
	case errors.Is(err, quark.ErrDownloadUnsupported):
		return http.StatusForbidden, "download unavailable: " + err.Error()
	case errors.Is(err, os.ErrPermission), errors.Is(err, quark.ErrAuthExpired):
		return http.StatusForbidden, "download unavailable: " + err.Error()
	case errors.Is(err, os.ErrNotExist), errors.Is(err, quark.ErrNotFound):
		return http.StatusNotFound, "download not found: " + err.Error()
	case errors.Is(err, quark.ErrRateLimited):
		return http.StatusTooManyRequests, "download rate limited: " + err.Error()
	default:
		return http.StatusBadGateway, "download failed: " + err.Error()
	}
}

func withDownloadResponse(next http.Handler, logf func(string, ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		r, spans := normalizeRanges(r)
		st := &streamState{header: w.Header(), ranges: spans, mediaSeek: len(spans) > 0 && isMediaSeek(r)}
		st.single = len(spans) == 0 || len(spans) == 1 && !strings.HasPrefix(spans[0], "-")
		st.rollingClient = isRollingClient(r.UserAgent())
		ctx := context.WithValue(r.Context(), streamStateKey{}, st)
		dw := &deferredResponseWriter{ResponseWriter: w, state: st}
		next.ServeHTTP(dw, r.WithContext(ctx))

		err, fromOpen := st.failure()
		if err == nil {
			dw.commit()
			return
		}
		if dw.committed {
			// Headers and at least one byte already reached the client; the
			// response can only be truncated now. Still make the failure visible.
			if !errors.Is(err, context.Canceled) {
				logf("[dav] error %s %s: %v", r.Method, r.URL.Path, err)
			}
			return
		}
		status, message := downloadErrorResponse(err)
		h := dw.Header()
		for k := range h {
			delete(h, k)
		}
		h.Set("Content-Type", "text/plain; charset=utf-8")
		h.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_, _ = fmt.Fprintln(w, message)
		}
		if !fromOpen && !errors.Is(err, context.Canceled) {
			// x/net/webdav logs OpenFile errors itself; Read errors are
			// swallowed by ServeContent, so report them here.
			logf("[dav] error %s %s: %v", r.Method, r.URL.Path, err)
		}
	})
}

// withReadOnlyGuard rejects every mutating WebDAV method with 403 before
// x/net/webdav maps a permission error to a misleading status (for example its
// PUT handler reports 404 for any OpenFile error that is not ErrNotExist).
func withReadOnlyGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions, "PROPFIND":
			next.ServeHTTP(w, r)
		default:
			http.Error(w, "read-only WebDAV mount", http.StatusForbidden)
		}
	})
}

type trackingBody struct {
	body  io.ReadCloser
	state *requestBodyState
}

func (b *trackingBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	b.state.record(n, err)
	return n, err
}

func (b *trackingBody) Close() error { return b.body.Close() }

// withRequestState tracks PUT completeness and attaches the PROPFIND snapshot.
func withRequestState(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PROPFIND" {
			var snapshot propfindSnapshot
			// Avoid retaining the entire tree during a recursive listing.
			if depth := r.Header.Get("Depth"); depth == "1" || depth == "0" {
				snapshot = make(propfindSnapshot)
			}
			r = r.WithContext(context.WithValue(r.Context(), propfindKey{}, snapshot))
		}
		if r.Method != http.MethodPut || r.Body == nil {
			next.ServeHTTP(w, r)
			return
		}
		st := &requestBodyState{method: http.MethodPut, expected: r.ContentLength}
		ctx := context.WithValue(r.Context(), requestStateKey{}, st)
		r2 := r.WithContext(ctx)
		r2.Body = &trackingBody{body: r.Body, state: st}
		next.ServeHTTP(w, r2)
	})
}

func withBasicAuth(next http.Handler, username, password string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		userOK := subtle.ConstantTimeCompare([]byte(user), []byte(username)) == 1
		passOK := subtle.ConstantTimeCompare([]byte(pass), []byte(password)) == 1
		if !ok || !userOK || !passOK || username == "" || password == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="quarkdav", charset="UTF-8"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status      int
	bytes       int64
	rewriteTo   int // when non-zero, this status code is emitted as rewriteTo
	rewriteFrom int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status != 0 {
		return
	}
	if w.rewriteFrom != 0 && code == w.rewriteFrom {
		code = w.rewriteTo
	}
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(p)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func withAccessLog(next http.Handler, logf func(string, ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		if r.Method == http.MethodPut {
			// x/net/webdav returns 405 Method Not Allowed when io.Copy, Stat,
			// or Close fails during PUT (including upstream upload failures).
			// That is misleading to WebDAV clients; report a bad gateway.
			sw.rewriteFrom = http.StatusMethodNotAllowed
			sw.rewriteTo = http.StatusBadGateway
		}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		logf("[dav] %s %s -> %d (%d bytes, %s)", r.Method, r.URL.Path, sw.status, sw.bytes, time.Since(start).Round(time.Millisecond))
	})
}
