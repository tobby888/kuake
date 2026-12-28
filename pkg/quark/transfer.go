package quark

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	// Official renderer index.js, multipartDownload(): each part is
	// min(max(range_size || 2 MiB, 2 MiB), 4 MiB). The server currently returns
	// range_size ~= 19.5 MiB, which the official client clamps to 4 MiB.
	downloadSegmentSize = 4 << 20
	// Official renderer downloadPart(): retryThrow(fn, 2, 400) => the initial
	// attempt plus two retries, waiting 400ms between attempts.
	downloadMaxAttempts = 3
	downloadRetryEvery  = 400 * time.Millisecond
	maxDownloadHops     = 6
	// Official renderer downloadAtomicity(): the CDN GET carries this exact
	// Cache-Control value in addition to the account Cookie.
	downloadNoStoreCacheControl = "no-store, no-cache, must-revalidate, proxy-revalidate, max-age=0"
	downloadMaxPolls            = 120
	downloadPollEvery           = 500 * time.Millisecond
)

type downloadLink struct {
	URL  string
	Size int64
}

var (
	downloadAuthKeyRE = regexp.MustCompile(`auth_key=(\d+)`)
	downloadExpiresRE = regexp.MustCompile(`Expires=(\d+)`)
	cdnErrorCodeRE    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

// downloadURLExpiring reproduces the official checkDownloadUrlExpired():
// look for auth_key=<digits> (falling back to Expires=<digits>) and treat the
// URL as stale once the current time is within 1800 seconds of that epoch.
// URLs without either numeric field are never considered stale proactively;
// they are refreshed only after the CDN rejects them.
func downloadURLExpiring(rawURL string, now time.Time) bool {
	m := downloadAuthKeyRE.FindStringSubmatch(rawURL)
	if m == nil {
		m = downloadExpiresRE.FindStringSubmatch(rawURL)
	}
	if len(m) < 2 {
		return false
	}
	sec, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return false
	}
	expireAt := sec - 1800
	if expireAt <= 0 {
		return true
	}
	// Same boundary as the official Date.now() >= 1000 * (value - 1800).
	return now.Unix() >= expireAt
}

// Open API links use the skill's five-minute margin. Applying the desktop
// window to short-lived links could force a new signing call on every read.
func (c *Client) downloadURLExpiring(rawURL string, now time.Time) bool {
	if !c.IsOAuth() {
		return downloadURLExpiring(rawURL, now)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return true
	}
	q := u.Query()
	for _, key := range []string{"auth_key", "Expires", "expires"} {
		stamp, _, _ := strings.Cut(q.Get(key), "-")
		if sec, err := strconv.ParseInt(stamp, 10, 64); err == nil && sec > 0 {
			return now.Add(5*time.Minute).Unix() >= sec
		}
	}
	return false
}

func (c *Client) evictDownloadLink(fid string) {
	c.dlMu.Lock()
	delete(c.dlCache, fid)
	// A flight started before a mutation must not repopulate the cache.
	delete(c.dlPending, fid)
	c.dlMu.Unlock()
}

// Concurrent range requests can fail with the same stale signature even
// after another request has already obtained a replacement.
func (c *Client) rejectDownloadLink(fid, rejected string) {
	c.dlMu.Lock()
	if c.dlCache[fid].URL == rejected {
		delete(c.dlCache, fid)
	}
	c.dlMu.Unlock()
}

type downloadFlight struct {
	done chan struct{}
	link downloadLink
	err  error
}

func (c *Client) getDownloadLink(ctx context.Context, fid string) (downloadLink, error) {
	if strings.TrimSpace(fid) == "" {
		return downloadLink{}, errors.New("download requires fid")
	}
	// Players frequently open several requests for the same file together.
	// Share the signing call but let each waiter leave independently. If a
	// seek cancels the owner, another still-interested waiter takes its place.
	for {
		if err := ctx.Err(); err != nil {
			return downloadLink{}, err
		}
		c.dlMu.Lock()
		if link, ok := c.dlCache[fid]; ok && !c.downloadURLExpiring(link.URL, time.Now()) {
			c.dlMu.Unlock()
			return link, nil
		}
		if pending := c.dlPending[fid]; pending != nil {
			c.dlMu.Unlock()
			select {
			case <-ctx.Done():
				return downloadLink{}, ctx.Err()
			case <-pending.done:
				if isContextError(pending.err) {
					continue
				}
				return pending.link, pending.err
			}
		}
		call := &downloadFlight{done: make(chan struct{})}
		c.dlPending[fid] = call
		c.dlMu.Unlock()

		call.link, call.err = c.fetchDownloadLink(ctx, fid)
		c.dlMu.Lock()
		if c.dlPending[fid] == call {
			delete(c.dlPending, fid)
			if call.err == nil {
				if len(c.dlCache) >= 1024 {
					c.dlCache = make(map[string]downloadLink)
				}
				c.dlCache[fid] = call.link
			}
		}
		close(call.done)
		c.dlMu.Unlock()
		return call.link, call.err
	}
}

func (c *Client) fetchDownloadLink(ctx context.Context, fid string) (downloadLink, error) {
	if c.IsOAuth() {
		var data struct {
			URL  string          `json:"download_url"`
			Size json.RawMessage `json:"size"`
		}
		if err := c.openAPI(ctx, http.MethodPost, oauthDownloadPath, nil, map[string]string{"fid": fid}, &data); err != nil {
			return downloadLink{}, fmt.Errorf("request OAuth download URL: %w", err)
		}
		u, err := c.validateDataURL(data.URL)
		if err != nil {
			return downloadLink{}, errors.New("invalid OAuth download URL returned by Quark")
		}
		return downloadLink{URL: u.String(), Size: flexInt(data.Size)}, nil
	}
	// Official renderer getDownloadFileInfo() / updateDownloadUrl(): POST
	// {"fids":[fid],"support_error_code":["41060"]}. support_error_code asks
	// the server to surface copyright-restricted files as code 41060 instead
	// of a generic failure. token/parse_mode/speedup_session are only added by
	// the official client for speed-up or privacy-space downloads, which this
	// WebDAV mount does not use.
	payload := map[string]any{
		"fids":               []string{fid},
		"support_error_code": []string{"41060"},
	}
	env, err := c.doJSON(ctx, http.MethodPost, "/1/clouddrive/file/download", nil, payload)
	if err != nil {
		return downloadLink{}, fmt.Errorf("request download URL: %w", err)
	}
	var value any
	if len(env.Data) > 0 {
		if err := json.Unmarshal(env.Data, &value); err != nil {
			return downloadLink{}, fmt.Errorf("decode download response: %w", err)
		}
	}
	if linkURL, size := findDownloadInfo(value); linkURL != "" {
		if _, err := c.validateDataURL(linkURL); err != nil {
			return downloadLink{}, err
		}
		return downloadLink{URL: linkURL, Size: size}, nil
	}

	root, _ := value.(map[string]any)
	taskID, _ := root["task_id"].(string)
	if taskID == "" {
		return downloadLink{}, errors.New("download response has neither download_url nor task_id")
	}
	for attempt := 0; attempt < downloadMaxPolls; attempt++ {
		if err := ctx.Err(); err != nil {
			return downloadLink{}, err
		}
		q := url.Values{}
		q.Set("task_id", taskID)
		q.Set("retry_index", strconv.Itoa(attempt))
		env, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/task", q, nil)
		if err != nil {
			return downloadLink{}, fmt.Errorf("poll download task: %w", err)
		}
		var data any
		if len(env.Data) > 0 {
			if err := json.Unmarshal(env.Data, &data); err != nil {
				return downloadLink{}, fmt.Errorf("decode download task: %w", err)
			}
		}
		obj, _ := data.(map[string]any)
		status := anyInt(obj["status"])
		if status == 3 || status < 0 {
			return downloadLink{}, fmt.Errorf("download task %s failed (status=%d)", taskID, status)
		}
		if status == 2 || obj["finish"] == true {
			linkURL, size := findDownloadInfo(obj)
			if linkURL == "" {
				return downloadLink{}, errors.New("download task finished without download_url")
			}
			if _, err := c.validateDataURL(linkURL); err != nil {
				return downloadLink{}, err
			}
			return downloadLink{URL: linkURL, Size: size}, nil
		}
		if err := sleepWithContext(ctx, downloadPollEvery); err != nil {
			return downloadLink{}, err
		}
	}
	return downloadLink{}, fmt.Errorf("download link task %s timed out", taskID)
}

// PrepareDownload resolves (or reuses) the signed CDN URL for fid. WebDAV
// uses it for direct file opens such as COPY. HTTP GET defers signing until
// the first read, so HEAD, conditional responses and metadata probes do not
// consume download requests.
func (c *Client) PrepareDownload(ctx context.Context, fid string) error {
	_, err := c.getDownloadLink(ctx, fid)
	return err
}

// ResolveDownloadURL returns the signed CDN URL for fid, reusing the cached
// link until the official expiry rule (auth_key/Expires with a 1800 second
// margin) says it is stale. The URL is a credential: redirect delivery hands
// it to the WebDAV client in a Location header, so callers must never log it
// or include it in error messages. OAuth downloads require a private CDN
// cookie and must be relayed through OpenReader.
func (c *Client) ResolveDownloadURL(ctx context.Context, fid string) (string, error) {
	if c.IsOAuth() {
		return "", fmt.Errorf("%w: OAuth 下载请使用 relay 中转模式", ErrOAuthUnsupported)
	}
	link, err := c.getDownloadLink(ctx, fid)
	if err != nil {
		return "", err
	}
	return link.URL, nil
}

func anyInt(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int:
		return int64(x)
	case int64:
		return x
	case json.Number:
		i, _ := x.Int64()
		return i
	case string:
		i, _ := strconv.ParseInt(x, 10, 64)
		return i
	}
	return 0
}

// findDownloadInfo recursively walks JSON arrays/objects looking for a
// download_url. Quark has returned the link as data[], data.download_url, and
// data.task_resp.data[].download_url over time.
func findDownloadInfo(v any) (string, int64) {
	switch x := v.(type) {
	case []any:
		for _, item := range x {
			if u, size := findDownloadInfo(item); u != "" {
				return u, size
			}
		}
	case map[string]any:
		if s, ok := x["download_url"].(string); ok && strings.TrimSpace(s) != "" {
			size := anyInt(x["size"])
			if size == 0 {
				if n, ok := x["file_size"]; ok {
					size = anyInt(n)
				}
			}
			return strings.TrimSpace(s), size
		}
		for _, key := range []string{"task_resp", "list", "data", "files", "file_list"} {
			if child, ok := x[key]; ok {
				if u, size := findDownloadInfo(child); u != "" {
					return u, size
				}
			}
		}
	}
	return "", 0
}

func (c *Client) validateDataURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil {
		return nil, errors.New("invalid data URL returned by Quark")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" || (c.opts.AllowInsecure && scheme == "http") {
		return u, nil
	}
	return nil, fmt.Errorf("unsafe data URL scheme %q returned by Quark", u.Scheme)
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func hostMayReceiveCookies(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return false
	}
	if host == "quark.cn" || strings.HasSuffix(host, ".quark.cn") {
		return true
	}
	if host == "uc.cn" || strings.HasSuffix(host, ".uc.cn") {
		return true
	}
	return false
}

func (c *Client) dataHeaders(req *http.Request, withCookies bool) {
	if c.IsOAuth() {
		// The Open API CDN expects its own cookie, never desktop cookies or
		// WSG headers. Re-evaluate the destination on every redirect.
		if withCookies && (req.URL.Scheme == "https" || (c.opts.AllowInsecure && isLoopbackHost(req.URL.Hostname()))) {
			req.Header.Set("X-Agent-ID", oauthAgentID)
			req.Header.Set("Cookie", c.oauthDownloadCookie())
		}
		return
	}
	req.Header.Set("Cache-Control", downloadNoStoreCacheControl)
	if withCookies && c.profile.rendererHeaders {
		// First-party renderer-style request: same browser envelope as
		// setAPIHeaders, without the historical Origin/Referer pair.
		c.setAPIHeaders(req, false)
	} else {
		req.Header.Set("Referer", "https://pan.quark.cn/")
		req.Header.Set("Origin", "https://pan.quark.cn")
		req.Header.Set("User-Agent", c.opts.UserAgent)
	}
	if withCookies {
		cookie := c.store.Header()
		if c.nativeAuth.Complete() {
			// The download CDN callback accepts the native __kuus token but
			// rejects the multi-cookie renderer jar: sending __uus/ctoken or
			// the web fallback cookies alongside it yields "auth expired".
			// Match the PC downloader and send only __kuus for every native
			// session, including sessions exported from the official client
			// (which have no Independent marker).
			cookie = ""
			if kuus := c.store.Get("__kuus"); kuus != "" {
				cookie = "__kuus=" + kuus
			}
		}
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		// The official renderer adds these account-bound WSG headers to
		// first-party quark.cn requests. OSS/CDN credentials are separate.
		c.setNativeAuthHeaders(req)
	}
}

type boundedReadCloser struct {
	Reader io.Reader
	Closer io.Closer
}

func (b *boundedReadCloser) Read(p []byte) (int, error) { return b.Reader.Read(p) }
func (b *boundedReadCloser) Close() error               { return b.Closer.Close() }

func parseContentRangeStart(value string) (start int64, total int64, ok bool) {
	start, _, total, ok = parseContentRange(value)
	return
}

func parseContentRange(value string) (start, end, total int64, ok bool) {
	value = strings.TrimSpace(value)
	unit, span, found := strings.Cut(value, " ")
	if !found || !strings.EqualFold(unit, "bytes") {
		return
	}
	pair, length, found := strings.Cut(strings.TrimSpace(span), "/")
	if !found {
		return
	}
	first, last, found := strings.Cut(pair, "-")
	a, err1 := strconv.ParseUint(first, 10, 63)
	b, err2 := strconv.ParseUint(last, 10, 63)
	if !found || err1 != nil || err2 != nil || b < a {
		return
	}
	total = -1
	if length != "*" {
		n, err := strconv.ParseUint(length, 10, 63)
		if err != nil || b >= n {
			return
		}
		total = int64(n)
	}
	return int64(a), int64(b), total, true
}

func drainSmall(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 16<<10))
		_ = resp.Body.Close()
	}
}

// cdnHTTPError describes a non-success CDN response. Code is the OSS <Code>
// element when the server returned an XML error document, otherwise empty.
// The signed URL, Cookie and request headers are deliberately never included.
type cdnHTTPError struct {
	StatusCode int
	Code       string
}

func (e *cdnHTTPError) Error() string {
	text := http.StatusText(e.StatusCode)
	switch {
	case e.Code != "" && text != "":
		return fmt.Sprintf("download CDN returned HTTP %d %s (%s)", e.StatusCode, text, e.Code)
	case e.Code != "":
		return fmt.Sprintf("download CDN returned HTTP %d (%s)", e.StatusCode, e.Code)
	case text != "":
		return fmt.Sprintf("download CDN returned HTTP %d %s", e.StatusCode, text)
	default:
		return fmt.Sprintf("download CDN returned HTTP %d", e.StatusCode)
	}
}

// readCDNErrorCode mirrors the official transport's failure path: only an
// application/xml error document is parsed, and its <Code> is reported instead
// of the raw body. Plain HTML/text bodies (for example Tengine's 412 page) are
// discarded so they never end up in logs or error strings.
func readCDNErrorCode(resp *http.Response) string {
	if resp == nil || resp.Body == nil {
		return ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(resp.Header.Get("Content-Type"), ";", 2)[0]))
	if ct != "application/xml" {
		return ""
	}
	var parsed struct {
		Code string `xml:"Code"`
	}
	if err := xml.Unmarshal(body, &parsed); err != nil {
		return ""
	}
	if !cdnErrorCodeRE.MatchString(parsed.Code) {
		return ""
	}
	return parsed.Code
}

// openDownloadRange requests bytes [offset, seg.end) from the CDN.
//
// It follows the official renderer's downloadAtomicity()/downloadPart()
// behaviour: send the account Cookie plus the exact no-store Cache-Control,
// use an inclusive Range, accept 200 and 206, and retry the part up to two
// times (400ms apart). A stale signed URL is detected by
// downloadURLExpiring(); a 401/403/412 from the CDN additionally evicts the
// cached URL so the next attempt asks /1/clouddrive/file/download for a fresh
// one. Quark cookies are only sent to Quark/UC hosts or to loopback CDNs in
// explicit test mode.
func (c *Client) openDownloadRange(ctx context.Context, fid string, offset, sizeHint int64, seg *downloadSegment) (io.ReadCloser, error) {
	endExclusive := seg.end
	if endExclusive >= 0 && endExclusive <= offset {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	var lastErr error
	for seg.attempts < downloadMaxAttempts {
		if seg.attempts > 0 {
			if err := sleepWithContext(ctx, downloadRetryEvery); err != nil {
				return nil, err
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		seg.attempts++
		link, err := c.getDownloadLink(ctx, fid)
		if err != nil {
			return nil, err
		}
		current, err := c.validateDataURL(link.URL)
		if err != nil {
			return nil, err
		}
		retry := false
		for hop := 0; hop <= maxDownloadHops; hop++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
			if err != nil {
				return nil, errors.New("invalid CDN download request")
			}
			c.refreshNativeCookies(time.Now())
			withCookies := hostMayReceiveCookies(current.Hostname()) || (c.opts.AllowInsecure && isLoopbackHost(current.Hostname()))
			c.dataHeaders(req, withCookies)
			req.Header.Set("Accept", "*/*")
			req.Header.Set("Accept-Encoding", "identity")
			if endExclusive >= 0 {
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, endExclusive-1))
			} else {
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			}
			resp, err := c.dataClient.Do(req)
			if err != nil {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				// net/http's *url.Error contains the entire signed URL.
				lastErr = errors.New("CDN download request failed")
				retry = true
				break
			}
			if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent {
				if enc := resp.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
					_ = resp.Body.Close()
					return nil, errors.New("download returned an encoded response to a byte range")
				}
			}
			switch resp.StatusCode {
			case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
				location := resp.Header.Get("Location")
				drainSmall(resp)
				if location == "" {
					return nil, errors.New("download redirect missing Location")
				}
				next, err := current.Parse(location)
				if err != nil {
					return nil, errors.New("invalid download redirect")
				}
				current, err = c.validateDataURL(next.String())
				if err != nil {
					return nil, err
				}
				if hop == maxDownloadHops {
					return nil, errors.New("too many download redirects")
				}
				continue
			case http.StatusPartialContent:
				start, end, total, ok := parseContentRange(resp.Header.Get("Content-Range"))
				if !ok || start != offset || (endExclusive >= 0 && end != endExclusive-1) ||
					(sizeHint >= 0 && total >= 0 && sizeHint != total) ||
					(resp.ContentLength >= 0 && resp.ContentLength != end-start+1) {
					_ = resp.Body.Close()
					return nil, errors.New("download returned an inconsistent Content-Range or Content-Length")
				}
				if endExclusive >= 0 {
					return &boundedReadCloser{Reader: io.LimitReader(resp.Body, endExclusive-offset), Closer: resp.Body}, nil
				}
				return resp.Body, nil
			case http.StatusOK:
				// Avoid repeatedly discarding multi-GiB prefixes if the CDN
				// ignores Range. A sequential transfer can reuse the full body.
				if offset > downloadSegmentSize {
					_ = resp.Body.Close()
					return nil, errors.New("CDN ignored Range on a large seek")
				}
				if (resp.ContentLength >= 0 && sizeHint >= 0 && resp.ContentLength != sizeHint) || resp.Header.Get("Content-Range") != "" {
					_ = resp.Body.Close()
					return nil, errors.New("download returned an inconsistent full response")
				}
				if offset > 0 {
					if _, err := io.CopyN(io.Discard, resp.Body, offset); err != nil {
						_ = resp.Body.Close()
						lastErr = fmt.Errorf("could not advance download stream to offset %d", offset)
						retry = true
						break
					}
				}
				if seg.limit > downloadSegmentSize {
					seg.end = seg.limit
					endExclusive = seg.limit
				}
				if endExclusive >= 0 {
					return &boundedReadCloser{Reader: io.LimitReader(resp.Body, endExclusive-offset), Closer: resp.Body}, nil
				}
				return resp.Body, nil
			case http.StatusRequestedRangeNotSatisfiable:
				drainSmall(resp)
				if offset == 0 && sizeHint == 0 {
					return io.NopCloser(bytes.NewReader(nil)), nil
				}
				if sizeHint >= 0 && offset >= sizeHint {
					return io.NopCloser(bytes.NewReader(nil)), nil
				}
				lastErr = fmt.Errorf("download range not satisfiable at offset %d", offset)
				retry = true
			case http.StatusUnauthorized, http.StatusForbidden, http.StatusPreconditionFailed:
				code := readCDNErrorCode(resp)
				c.rejectDownloadLink(fid, link.URL)
				// The renderer's 30-second loop can be just behind a request
				// that the CDN callback rejects as auth-expired. Rotate the
				// native __kuus now so the retry does not resend the rejected
				// value for another 400 ms attempt.
				if c.nativeAuth.UID != "" && c.nativeAuth.ServiceTicket != "" {
					c.forceRefreshNativeCookies(time.Now())
				}
				lastErr = &cdnHTTPError{StatusCode: resp.StatusCode, Code: code}
				retry = true
			case http.StatusNotFound:
				code := readCDNErrorCode(resp)
				c.rejectDownloadLink(fid, link.URL)
				return nil, fmt.Errorf("%w: %v", ErrNotFound, &cdnHTTPError{StatusCode: resp.StatusCode, Code: code})
			case http.StatusTooManyRequests:
				drainSmall(resp)
				return nil, &APIError{HTTPStatus: resp.StatusCode, Code: 429, Message: "download CDN rate limited", Endpoint: "/file/download", Tip: "下载失败，请稍后重试"}
			default:
				code := readCDNErrorCode(resp)
				lastErr = &cdnHTTPError{StatusCode: resp.StatusCode, Code: code}
				if resp.StatusCode >= 500 {
					retry = true
				} else {
					return nil, lastErr
				}
			}
			if retry {
				break
			}
		}
		if !retry {
			break
		}
	}
	if lastErr == nil {
		lastErr = errors.New("download failed")
	}
	return nil, lastErr
}
