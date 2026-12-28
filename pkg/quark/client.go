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
	// window in the historical Windows desktop client 7.7.5.1119. The native Electron UA
	// is followed by the suffix appended by
	// generateUserAgentForFusionQuantumWindow() in main.js:
	//
	//	quark-cloud-drive/2.5.40 Channel/pckk_other_ch
	//
	// On macOS NewClient selects DefaultMacUserAgent; on Windows it selects
	// DefaultWindowsDesktopUserAgent. Both use their matching desktop profile;
	// see platform.go. This Channel-suffixed value remains for legacy Windows
	// compatibility and historical download tests.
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
// point them at a host you do not trust, because requests carry credentials.
type Options struct {
	DriveBaseURL string
	AuthBaseURL  string
	PanBaseURL   string
	// OpenBaseURL overrides the official OAuth and Open API host for tests.
	OpenBaseURL string
	// OAuth restores a browser authorization without using desktop cookies.
	OAuth *OAuthSession
	// UserAgent overrides the desktop User-Agent for Drive API and CDN
	// requests. Leave empty for the platform default (DefaultMacUserAgent on
	// macOS, DefaultWindowsDesktopUserAgent on Windows, DefaultUserAgent
	// otherwise); a plain browser UA makes
	// /1/clouddrive/file/download reject large files with code 23018.
	UserAgent string
	// Platform selects the desktop request profile. The zero value follows
	// runtime.GOOS: macOS uses the darwin desktop profile, Windows uses the
	// Windows 7.7.5.1119 desktop profile, and other systems keep the original
	// legacy profile. Set PlatformDarwin or PlatformWindowsDesktop to exercise
	// either desktop protocol explicitly, or PlatformWindows to pin legacy.
	Platform PlatformProfile
	// DeviceModel overrides the device_model request parameter on desktop
	// profiles. Leave empty to use the detected model (Mac marketing model or
	// Windows manufacturer), with "Mac"/"Windows" fallbacks.
	DeviceModel string
	// NativeAuth carries the account-bound WSG headers issued by the official
	// desktop client (macOS or Windows). It is normally filled from
	// Session.NativeAuth, never from an untrusted QR or server response alone.
	NativeAuth *NativeAuth
	// NativeAccountBaseURL overrides the WSG account gateway used by the
	// independent desktop QR login implementation. Leave empty for the
	// production host https://access-open.quark.cn; tests may point it at an
	// httptest server (with AllowInsecure-style http:// URLs).
	NativeAccountBaseURL string
	CacheTTL             time.Duration
	// AllowInsecure permits http:// download and upload URLs. It is intended for
	// httptest servers only; production Quark URLs are HTTPS.
	AllowInsecure bool
	// Transport overrides the base HTTP transport (for tests or proxies).
	Transport http.RoundTripper
	// DownloadSegmentSize bounds each CDN Range request. Zero uses 4 MiB.
	DownloadSegmentSize int64
	// DisablePrefetch keeps a single CDN request in flight per reader.
	// By default, sequential reads overlap one subsequent range, or two
	// for readers using EnableVideoPrefetch.
	DisablePrefetch bool
}

// Client is an authenticated Quark web API client. It is safe for concurrent
// use; writes are serialized by the WebDAV layer, not by this type.
type Client struct {
	opts        Options
	profile     desktopProfile
	store       *CookieStore
	apiClient   *http.Client
	loginClient *http.Client
	dataClient  *http.Client
	nativeAuth  NativeAuth
	// nativeCookies mirrors the official main process's in-memory __kuus /
	// __uus refresh state. Values and update clocks are kept together so
	// concurrent playback workers never compare or rotate stale snapshots.
	nativeCookies nativeCookieState
	oauth         *oauthState
	// nativeDevice is the stable, non-secret device identity used in
	// client_info for the independent native account protocol.
	nativeDevice nativeAccountDevice

	cacheMu  sync.Mutex
	dirCache map[string]*dirCacheEntry

	dlMu      sync.Mutex
	dlCache   map[string]downloadLink
	dlPending map[string]*downloadFlight

	downloadSegmentSize int64
	// retryDelay is an internal test seam for idempotent GET transport
	// failures. Nil uses the production exponential backoff.
	retryDelay func(attempt int) time.Duration
}

type dirCacheEntry struct {
	done   chan struct{}
	dir    *dirSnapshot
	err    error
	loaded time.Time
}

// NewClient restores an OAuth session or builds a client around a cookie store.
func NewClient(store *CookieStore, opts Options) *Client {
	if opts.OAuth != nil {
		return NewOAuthClient(opts)
	}
	return newClient(store, opts, false)
}

// NewOAuthClient prepares a fresh browser login or restores opts.OAuth.
// Do not discover desktop device IDs or initialize a renderer for this path.
func NewOAuthClient(opts Options) *Client {
	opts.NativeAuth = nil
	return newClient(nil, opts, true)
}

func newClient(store *CookieStore, opts Options, oauth bool) *Client {
	if store == nil {
		store = NewCookieStore("")
	}
	if opts.DriveBaseURL == "" {
		opts.DriveBaseURL = DefaultDriveBase
	}
	if opts.AuthBaseURL == "" {
		opts.AuthBaseURL = DefaultAuthBase
	}
	if opts.OpenBaseURL == "" {
		opts.OpenBaseURL = DefaultOpenBase
	}
	if opts.PanBaseURL == "" {
		opts.PanBaseURL = DefaultPanBase
	}
	if opts.NativeAccountBaseURL == "" {
		opts.NativeAccountBaseURL = DefaultNativeAccountBase
	}
	var profile desktopProfile
	if !oauth {
		profile = newDesktopProfile(opts.Platform)
	}
	if model := strings.TrimSpace(opts.DeviceModel); model != "" {
		profile.deviceName = model
	}
	if opts.UserAgent == "" {
		opts.UserAgent = profile.userAgent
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
	opts.NativeAccountBaseURL = strings.TrimRight(opts.NativeAccountBaseURL, "/")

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
		profile:             profile,
		store:               store,
		dirCache:            make(map[string]*dirCacheEntry),
		dlCache:             make(map[string]downloadLink),
		dlPending:           make(map[string]*downloadFlight),
		downloadSegmentSize: opts.DownloadSegmentSize,
	}
	if !oauth {
		c.nativeDevice = newNativeAccountDevice()
	}
	if opts.OAuth != nil {
		c.oauth = &oauthState{session: *opts.OAuth}
		c.opts.OAuth = nil
	}
	if opts.NativeAuth.Complete() {
		c.nativeAuth = *opts.NativeAuth
		knownUTDID := discoverNativeUTDID()
		if knownUTDID != "" && (c.nativeAuth.UTDID == "" || strings.HasPrefix(c.nativeAuth.UTDID, "qre")) {
			// Sessions created before UTDID discovery persisted a random qre…
			// identifier. Adopt the machine's registered identity so the Drive
			// device-limit callback accepts file operations.
			c.nativeAuth.UTDID = knownUTDID
			c.nativeDevice.UTDID = knownUTDID
			opts.NativeAuth.UTDID = knownUTDID
		} else if c.nativeAuth.UTDID != "" {
			c.nativeDevice.UTDID = c.nativeAuth.UTDID
		}
		if c.nativeAuth.UMID != "" {
			c.nativeDevice.UMID = c.nativeAuth.UMID
		}
		if c.nativeAuth.Machine != "" {
			c.nativeDevice.Machine = c.nativeAuth.Machine
		}
		// Sessions exported from the official desktop client contain only the
		// opaque kps_wg header; recover the uid/service_ticket sealed inside it
		// so short-lived __kuus/__uus cookies can still be refreshed. Without
		// this the CDN rejects stale cookies with 403 [auth expired].
		c.recoverNativeAuthSecrets()
	}
	// Production desktop first-party JSON requests go through the official
	// renderer browser bridge when a native session is available, with a
	// Chromium TLS/HTTP2 fallback for non-bridged paths. Custom transports
	// (tests and explicit proxies) keep full control, and CDN/OSS keep the Go
	// base.
	apiBase := base
	loginBase := base
	var chromeRT *firstPartyChromeTransport
	if profile.rendererHeaders && opts.Transport == nil {
		chromeRT = newFirstPartyChromeTransport(base)
		chromeRT.rendererPlatform = profile.rendererPlatform
		chromeRT.store = store
		chromeRT.authFn = func() NativeAuth { return c.nativeAuth }
		if opts.NativeAuth != nil && opts.NativeAuth.Complete() {
			// A saved native desktop session gets a fresh isolated official
			// renderer on first use, with cookies and WSG headers injected.
			// Fresh QR clients attach their authenticated login bridge instead;
			// legacy/public sessions keep the TLS-impersonation fallback.
			// Sessions marked Independent were established without an installed
			// client and must stay on the direct first-party transport.
			// Windows native sessions now speak the complete renderer protocol
			// directly (common params, device UTDID, live __kuus/__uus). Do not
			// consult or launch the installed client for old Windows sessions
			// that predate the Independent marker: doing so made TUI startup wait
			// for an isolated Electron process and also failed under low-integrity
			// terminals. The official bridge remains available for native macOS.
			if (opts.NativeAuth == nil || !opts.NativeAuth.Independent) && profile.rendererPlatform != "windows" {
				chromeRT.factory = newOfficialBrowserBridge
			}
		}
		apiBase = chromeRT
		loginBase = chromeRT
	}
	cookieRT := &cookieTransport{base: loginBase, store: store}
	// doJSON tracks whether a 401 response rotated the cookie. Merging it
	// in cookieTransport as well would lose that signal and could reapply a
	// stale cookie when several upload workers receive replies together.
	c.apiClient = &http.Client{Transport: apiBase, Timeout: 60 * time.Second, CheckRedirect: noRedirect}
	c.loginClient = &http.Client{Transport: cookieRT, Timeout: 30 * time.Second, CheckRedirect: noRedirect}
	// The data client deliberately has no cookie jar or automatic cookie
	// injection: it talks to OSS and CDNs, which are not first-party hosts.
	c.dataClient = &http.Client{Transport: base, Timeout: 0, CheckRedirect: noRedirect}
	return c
}

// Store returns the cookie store used by the client.
func (c *Client) Store() *CookieStore { return c.store }

// NativeAuth returns a copy of the official-client account headers currently
// attached to this client, or nil for a legacy web/CAS session.
func (c *Client) NativeAuth() *NativeAuth {
	if !c.nativeAuth.Complete() {
		return nil
	}
	copy := c.nativeAuth
	return &copy
}

// attachOfficialBridge gives this client's first-party transport an already
// authenticated official renderer, transferring ownership so the rendered
// login session can serve subsequent Drive API calls.
func (c *Client) attachOfficialBridge(b browserBridge) bool {
	if c == nil || c.apiClient == nil {
		return false
	}
	if t, ok := c.apiClient.Transport.(*firstPartyChromeTransport); ok {
		t.attachBridge(b)
		return true
	}
	return false
}

// detachOfficialBridge detaches the bridge without closing it (used when
// validation fails and the login caller still owns cleanup).
func (c *Client) detachOfficialBridge() {
	if c == nil || c.apiClient == nil {
		return
	}
	if t, ok := c.apiClient.Transport.(*firstPartyChromeTransport); ok {
		t.detachBridge()
	}
}

// Close terminates any official-renderer child process owned by this client
// and removes its temporary profile. It is safe to call multiple times.
func (c *Client) Close() {
	if c == nil || c.apiClient == nil {
		return
	}
	if t, ok := c.apiClient.Transport.(*firstPartyChromeTransport); ok {
		t.closeBridge()
	}
}

// disableOfficialBridgeFactory turns a desktop first-party transport into its
// direct TLS fallback for the independent native login path. It does not
// affect a bridge that was already attached explicitly.
func (c *Client) disableOfficialBridgeFactory() {
	if c == nil || c.apiClient == nil {
		return
	}
	if t, ok := c.apiClient.Transport.(*firstPartyChromeTransport); ok {
		t.disableOfficialBridgeFactory()
	}
}

// UsesDefaultEndpoints reports whether this client talks to the production
// Quark hosts. The official-client login bridge is only used for those hosts;
// custom gateways and httptest fixtures keep the public CAS flow.
func (c *Client) UsesDefaultEndpoints() bool {
	return c.opts.DriveBaseURL == DefaultDriveBase &&
		c.opts.AuthBaseURL == DefaultAuthBase &&
		c.opts.PanBaseURL == DefaultPanBase
}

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

const (
	maxAPIAttempts          = 3
	maxAPITransportAttempts = 14
)

// networkRetryDelay keeps the first retries responsive, then waits two
// seconds between attempts. Fourteen GET attempts cover about 22 seconds,
// enough for short route changes or exhausted macOS ephemeral-port pools to
// recover without masking a persistent failure forever.
func (c *Client) networkRetryDelay(attempt int) time.Duration {
	if c.retryDelay != nil {
		return c.retryDelay(attempt)
	}
	delay := 300 * time.Millisecond
	for i := 0; i < attempt && delay < 2*time.Second; i++ {
		delay *= 2
	}
	if delay > 2*time.Second {
		delay = 2 * time.Second
	}
	return delay
}

func (c *Client) setAPIHeaders(req *http.Request, hasBody bool) {
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if c.profile.rendererHeaders {
		// Values captured from the official desktop renderer's XHR final
		// headers (CDP requestWillBeSentExtraInfo): Chromium client hints,
		// Fetch Metadata, Accept-Language, and NO Origin/Referer. The old Go
		// Origin/Referer and Channel-suffixed UA do not belong to this
		// renderer request and trigger 14007 "[parms forbid]".
		req.Header.Set("Accept-Language", macAcceptLanguage)
		if c.profile.rendererPlatform == "windows" {
			req.Header.Set("Sec-CH-UA", winSecCHUA)
			req.Header.Set("Sec-CH-UA-Mobile", winSecCHUAMobile)
			req.Header.Set("Sec-CH-UA-Platform", winSecCHUAPlatform)
		} else {
			req.Header.Set("Sec-CH-UA", macSecCHUA)
			req.Header.Set("Sec-CH-UA-Mobile", macSecCHUAMobile)
			req.Header.Set("Sec-CH-UA-Platform", macSecCHUAPlatform)
		}
		req.Header.Set("Sec-Fetch-Site", macSecFetchSite)
		req.Header.Set("Sec-Fetch-Mode", macSecFetchMode)
		req.Header.Set("Sec-Fetch-Dest", macSecFetchDest)
		// The explicit browser value prevents Go's transport from
		// substituting "gzip" and signals that doJSON must decode any
		// Content-Encoding itself.
		req.Header.Set("Accept-Encoding", macAcceptEncoding)
		req.Header.Set("Priority", macPriority)
	} else {
		req.Header.Set("Origin", "https://pan.quark.cn")
		req.Header.Set("Referer", "https://pan.quark.cn/")
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
	c.setNativeAuthHeaders(req)
}

func (c *Client) setNativeAuthHeaders(req *http.Request) {
	if !c.nativeAuth.Complete() {
		return
	}
	req.Header.Set("X-U-KPS-WG", c.nativeAuth.KPS)
	req.Header.Set("X-U-SIGN-WG", c.nativeAuth.Sign)
	req.Header.Set("X-U-VCODE", c.nativeAuth.VCode)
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
	return c.doJSONMode(ctx, method, endpoint, query, payload, false)
}

// doJSONWSG is doJSON for the official renderer's WSG-wrapped endpoints. The
// JSON body is AES-128-CBC encrypted and sent as a base64 string with
// X-U-Content-Encoding: wg. Responses carrying the same header are decrypted
// before the envelope is parsed.
func (c *Client) doJSONWSG(ctx context.Context, method, endpoint string, query url.Values, payload any) (*envelope, error) {
	return c.doJSONMode(ctx, method, endpoint, query, payload, true)
}

func (c *Client) doJSONMode(ctx context.Context, method, endpoint string, query url.Values, payload any, wsg bool) (*envelope, error) {
	if c.IsOAuth() {
		return nil, ErrOAuthUnsupported
	}
	var bodyBytes []byte
	var err error
	if payload != nil {
		bodyBytes, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshal %s request: %w", endpoint, err)
		}
		if wsg {
			encrypted, encErr := nativeWSGEncryptBase64(nativeWSGNumber, bodyBytes)
			if encErr != nil {
				return nil, fmt.Errorf("encrypt %s request: %w", endpoint, encErr)
			}
			bodyBytes = []byte(encrypted)
		}
	}
	q := url.Values{}
	for k, vals := range query {
		q[k] = append([]string(nil), vals...)
	}
	c.profile.applyDriveDefaults(q)
	c.applyNativeRendererParams(q)
	fullURL := c.opts.DriveBaseURL + endpoint
	encoded := q.Encode()
	if c.profile.axiosEncoding {
		encoded = encodeQueryAxios(q)
	}
	if encoded != "" {
		fullURL += "?" + encoded
	}

	authRetried := false
	var lastErr error
	transportAttempt := 0
	for attempt := 0; attempt < maxAPIAttempts; attempt++ {
		c.refreshNativeCookies(time.Now())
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
		if wsg && len(bodyBytes) > 0 {
			req.Header.Set("X-U-Content-Encoding", "wg")
		}
		if cookie := c.store.Header(); cookie != "" {
			req.Header.Set("Cookie", cookie)
		}

		resp, err := c.apiClient.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if method == http.MethodGet {
				retryLimit := maxAPIAttempts
				if isRetryableTransportError(err) {
					retryLimit = maxAPITransportAttempts
				}
				for transportAttempt < retryLimit-1 {
					lastErr = err
					delay := c.networkRetryDelay(transportAttempt)
					transportAttempt++
					if err := sleepWithContext(ctx, delay); err != nil {
						return nil, err
					}
					resp, err = c.apiClient.Do(req)
					if err == nil {
						break
					}
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					// A retryable failure may be followed by a persistent
					// one (for example a certificate error). Do not spend
					// the long transient budget on that second class.
					if !isRetryableTransportError(err) && transportAttempt >= maxAPIAttempts-1 {
						break
					}
				}
			}
			if err != nil {
				return nil, fmt.Errorf("quark %s %s: %w", method, endpoint, err)
			}
		}
		changed := c.store.UpdateFromResponse(resp)
		if resp.Header.Get("X-Quarkdav-Bridge-Cookie-Changed") == "1" {
			changed = true
		}
		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse+1))
		contentEncoding := resp.Header.Get("Content-Encoding")
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read %s response: %w", endpoint, readErr)
		}
		if len(respBytes) > maxAPIResponse {
			return nil, fmt.Errorf("quark %s response exceeds %d bytes", endpoint, maxAPIResponse)
		}
		if len(respBytes) > 0 && contentEncoding != "" {
			respBytes, err = decodeContentEncoding(respBytes, contentEncoding, maxAPIResponse)
			if err != nil {
				return nil, fmt.Errorf("decode %s response: %w", endpoint, err)
			}
		}
		if len(respBytes) > 0 && strings.EqualFold(strings.TrimSpace(resp.Header.Get("X-U-Content-Encoding")), "wg") {
			respBytes, err = decodeWSGResponse(respBytes)
			if err != nil {
				return nil, fmt.Errorf("decrypt %s response: %w", endpoint, err)
			}
		}

		if resp.StatusCode == http.StatusUnauthorized {
			if !authRetried && attempt+1 < maxAPIAttempts && (changed || c.nativeAuth.UID != "" && c.nativeAuth.ServiceTicket != "") {
				if !changed {
					// The official main process rotates on its 30-second loop;
					// a synchronous 401 can arrive just before that tick. Force
					// one fresh native cookie instead of failing the request
					// with a cookie the gateway has already rejected.
					c.forceRefreshNativeCookies(time.Now())
				}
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
			if attempt < maxAPIAttempts-1 && delay <= 30*time.Second {
				if err := sleepWithContext(ctx, delay); err != nil {
					return nil, err
				}
				continue
			}
			return nil, &APIError{HTTPStatus: resp.StatusCode, Code: 429, Message: "too many requests", Endpoint: endpoint}
		}
		if resp.StatusCode >= 500 && method == http.MethodGet && attempt < maxAPIAttempts-1 {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			if err := sleepWithContext(ctx, c.networkRetryDelay(attempt)); err != nil {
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
		env.HTTPStatus = resp.StatusCode
		return &env, nil
	}
	return nil, fmt.Errorf("quark %s %s failed after retries: %w", method, endpoint, lastErr)
}

// InvalidateCache discards cached directory snapshots. Call it after an
// out-of-band mutation (for example after editing files in another client).
func (c *Client) InvalidateCache() {
	c.cacheMu.Lock()
	c.dirCache = make(map[string]*dirCacheEntry)
	c.cacheMu.Unlock()
}

func (c *Client) invalidateAll() { c.InvalidateCache() }

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
