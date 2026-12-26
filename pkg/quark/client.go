package quark

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultDriveBase = "https://drive-pc.quark.cn"
	DefaultAuthBase  = "https://uop.quark.cn"
	DefaultPanBase   = "https://pan.quark.cn"
	// DefaultUserAgent reproduces the User-Agent of the Cloud Drive renderer
	// window in the official desktop client 7.7.5.1119. The native Electron UA
	// is followed by the suffix appended by
	// generateUserAgentForFusionQuantumWindow() in main.js:
	//
	//	quark-cloud-drive/2.5.40 Channel/pckk_other_ch
	//
	// The /1/clouddrive/file/download endpoint only admits multi-GiB files for
	// requests carrying that desktop marker. A plain browser UA receives HTTP
	// 400, code 23018 "download file size limit[<fid>]".
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) QuarkPC/7.7.5.1119 Chrome/144.0.7559.86 Safari/537.36 quark-cloud-drive/2.5.40 Channel/pckk_other_ch"
	defaultCacheTTL  = 5 * time.Second
	maxAPIResponse   = 16 << 20
)

// Options configures a Client. The zero value uses Quark's production hosts.
// Base URL overrides exist for tests and compatible private gateways; never
// point them at a host you do not trust, because API requests carry cookies.
type Options struct {
	DriveBaseURL string
	AuthBaseURL  string
	PanBaseURL   string
	// UserAgent overrides the desktop User-Agent for Drive API and CDN
	// requests. Leave empty for DefaultUserAgent; a plain browser UA makes
	// /1/clouddrive/file/download reject large files with code 23018.
	UserAgent string
	CacheTTL  time.Duration
	// AllowInsecure permits http:// download and upload URLs. It is intended for
	// httptest servers only; production Quark URLs are HTTPS.
	AllowInsecure bool
	// Transport overrides the base HTTP transport (for tests or proxies).
	Transport http.RoundTripper
	// DownloadSegmentSize bounds each CDN Range request. Zero uses 4 MiB.
	DownloadSegmentSize int64
	// DisablePrefetch keeps a single CDN request in flight per reader.
	// By default, sequential reads overlap at most one subsequent range.
	DisablePrefetch bool
}

// Client is an authenticated Quark web API client. It is safe for concurrent
// use; writes are serialized by the WebDAV layer, not by this type.
type Client struct {
	opts        Options
	store       *CookieStore
	apiClient   *http.Client
	loginClient *http.Client
	dataClient  *http.Client

	cacheMu  sync.RWMutex
	dirCache map[string]dirCacheEntry

	dlMu      sync.Mutex
	dlCache   map[string]downloadLink
	dlPending map[string]*downloadFlight

	downloadSegmentSize int64
}

type dirCacheEntry struct {
	items   []FileItem
	expires time.Time
}

// NewClient builds a client around a cookie store. store may be nil.
func NewClient(store *CookieStore, opts Options) *Client {
	if store == nil {
		store = NewCookieStore("")
	}
	if opts.DriveBaseURL == "" {
		opts.DriveBaseURL = DefaultDriveBase
	}
	if opts.AuthBaseURL == "" {
		opts.AuthBaseURL = DefaultAuthBase
	}
	if opts.PanBaseURL == "" {
		opts.PanBaseURL = DefaultPanBase
	}
	if opts.UserAgent == "" {
		opts.UserAgent = DefaultUserAgent
	}
	if opts.CacheTTL == 0 {
		opts.CacheTTL = defaultCacheTTL
	}
	if opts.DownloadSegmentSize <= 0 {
		opts.DownloadSegmentSize = downloadSegmentSize
	}
	opts.DriveBaseURL = strings.TrimRight(opts.DriveBaseURL, "/")
	opts.AuthBaseURL = strings.TrimRight(opts.AuthBaseURL, "/")
	opts.PanBaseURL = strings.TrimRight(opts.PanBaseURL, "/")

	base := opts.Transport
	if base == nil {
		base = http.DefaultTransport
		if defaults, ok := base.(*http.Transport); ok {
			// Reuse connections across overlapping playback probes and OSS
			// workers. Bound the wait for headers without timing out a film.
			tr := defaults.Clone()
			tr.MaxIdleConnsPerHost = 8
			tr.ResponseHeaderTimeout = 60 * time.Second
			base = tr
		}
	}
	noRedirect := func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	c := &Client{
		opts:                opts,
		store:               store,
		dirCache:            make(map[string]dirCacheEntry),
		dlCache:             make(map[string]downloadLink),
		dlPending:           make(map[string]*downloadFlight),
		downloadSegmentSize: opts.DownloadSegmentSize,
	}
	cookieRT := &cookieTransport{base: base, store: store}
	// doJSON tracks whether a 401 response rotated the cookie. Merging it
	// in cookieTransport as well would lose that signal and could reapply a
	// stale cookie when several upload workers receive replies together.
	c.apiClient = &http.Client{Transport: base, Timeout: 60 * time.Second, CheckRedirect: noRedirect}
	c.loginClient = &http.Client{Transport: cookieRT, Timeout: 30 * time.Second, CheckRedirect: noRedirect}
	// The data client deliberately has no cookie jar or automatic cookie
	// injection: it talks to OSS and CDNs, which are not first-party hosts.
	c.dataClient = &http.Client{Transport: base, Timeout: 0, CheckRedirect: noRedirect}
	return c
}

// Store returns the cookie store used by the client.
func (c *Client) Store() *CookieStore { return c.store }

type cookieTransport struct {
	base  http.RoundTripper
	store *CookieStore
}

func (t *cookieTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	if cookie := t.store.Header(); cookie != "" {
		r.Header.Set("Cookie", cookie)
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	t.store.UpdateFromResponse(resp)
	return resp, nil
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) setAPIHeaders(req *http.Request, hasBody bool) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Origin", "https://pan.quark.cn")
	req.Header.Set("Referer", "https://pan.quark.cn/")
	req.Header.Set("User-Agent", c.opts.UserAgent)
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.Atoi(value); err == nil {
		if seconds < 0 {
			return 0
		}
		return time.Duration(seconds) * time.Second
	}
	if t, err := http.ParseTime(value); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}

// doJSON performs an authenticated drive API request. It retries idempotent
// GETs and rate-limited calls, merges rotated cookies on every response, and
// returns a validated business envelope.
func (c *Client) doJSON(ctx context.Context, method, endpoint string, query url.Values, payload any) (*envelope, error) {
	var bodyBytes []byte
	var err error
	if payload != nil {
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal %s request: %w", endpoint, err)
		}
	}
	q := url.Values{}
	for k, vals := range query {
		q[k] = append([]string(nil), vals...)
	}
	if !q.Has("pr") {
		q.Set("pr", "ucpro")
	}
	if !q.Has("fr") {
		q.Set("fr", "pc")
	}
	if !q.Has("uc_param_str") {
		q.Set("uc_param_str", "")
	}
	fullURL := c.opts.DriveBaseURL + endpoint
	if encoded := q.Encode(); encoded != "" {
		fullURL += "?" + encoded
	}

	const maxAttempts = 3
	authRetried := false
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var body io.Reader
		if len(bodyBytes) > 0 {
			body = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, fullURL, body)
		if err != nil {
			return nil, fmt.Errorf("build %s request: %w", endpoint, err)
		}
		c.setAPIHeaders(req, len(bodyBytes) > 0)
		if cookie := c.store.Header(); cookie != "" {
			req.Header.Set("Cookie", cookie)
		}

		resp, err := c.apiClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if method == http.MethodGet && attempt < maxAttempts-1 {
				lastErr = err
				if err := sleepWithContext(ctx, time.Duration(attempt+1)*300*time.Millisecond); err != nil {
					return nil, err
				}
				continue
			}
			return nil, fmt.Errorf("quark %s %s: %w", method, endpoint, err)
		}
		changed := c.store.UpdateFromResponse(resp)
		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read %s response: %w", endpoint, readErr)
		}
		if len(respBytes) > maxAPIResponse {
			return nil, fmt.Errorf("quark %s response exceeds %d bytes", endpoint, maxAPIResponse)
		}

		if resp.StatusCode == http.StatusUnauthorized {
			if !authRetried && changed && attempt+1 < maxAttempts {
				authRetried = true
				continue
			}
			return nil, &APIError{HTTPStatus: resp.StatusCode, Code: 31001, Message: "authentication rejected; run `quarkdav login` again", Endpoint: endpoint}
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			delay := parseRetryAfter(resp.Header.Get("Retry-After"), time.Now())
			if delay == 0 {
				delay = time.Duration(attempt+1) * 500 * time.Millisecond
			}
			if attempt < maxAttempts-1 && delay <= 30*time.Second {
				if err := sleepWithContext(ctx, delay); err != nil {
					return nil, err
				}
				continue
			}
			return nil, &APIError{HTTPStatus: resp.StatusCode, Code: 429, Message: "too many requests", Endpoint: endpoint}
		}
		if resp.StatusCode >= 500 && method == http.MethodGet && attempt < maxAttempts-1 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			if err := sleepWithContext(ctx, time.Duration(attempt+1)*300*time.Millisecond); err != nil {
				return nil, err
			}
			continue
		}

		var env envelope
		decodeErr := json.Unmarshal(respBytes, &env)
		if decodeErr != nil {
			msg := "non-JSON response"
			if resp.StatusCode >= 400 {
				msg = trimForError(string(respBytes), 200)
			} else {
				msg = "invalid JSON response"
			}
			if resp.StatusCode >= 400 {
				return nil, &APIError{HTTPStatus: resp.StatusCode, Message: msg, Endpoint: endpoint}
			}
			return nil, fmt.Errorf("decode quark %s response: %w", endpoint, decodeErr)
		}
		if env.Code != 0 {
			return nil, apiError(endpoint, resp.StatusCode, env)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, apiError(endpoint, resp.StatusCode, env)
		}
		return &env, nil
	}
	return nil, fmt.Errorf("quark %s %s failed after retries: %w", method, endpoint, lastErr)
}

// InvalidateCache discards cached directory snapshots. Call it after an
// out-of-band mutation (for example after editing files in another client).
func (c *Client) InvalidateCache() {
	c.cacheMu.Lock()
	c.dirCache = make(map[string]dirCacheEntry)
	c.cacheMu.Unlock()
}

func (c *Client) invalidateAll() { c.InvalidateCache() }

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
