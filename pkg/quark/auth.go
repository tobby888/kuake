package quark

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	qrStatusSuccess = 2000000
	qrStatusWaiting = 50004001
	qrStatusExpired = 50004002
	qrStatusScanned = 50004003
	qrStatusCancel  = 50004004
	maxLoginBody    = 8 << 20
	maxLoginHops    = 8
)

// QRStatus is the state of a QR login poll.
type QRStatus string

const (
	QRWaiting   QRStatus = "waiting"
	QRScanned   QRStatus = "scanned"
	QRConfirmed QRStatus = "confirmed"
	QRExpired   QRStatus = "expired"
	QRCanceled  QRStatus = "canceled"
	QRFailed    QRStatus = "failed"
)

// QRLogin is one QR login attempt. The token and request id are short-lived
// login secrets and are intentionally unexported.
type QRLogin struct {
	URL       string
	requestID string
	token     string
	traceID   string
	native    bool
}

// QRPoll is the result of one poll. Ticket is only set when Status is
// QRConfirmed and is unexported so callers cannot accidentally log it.
type QRPoll struct {
	Status  QRStatus
	Message string
	ticket  string
	// uidString is the native account id returned by cas.getServiceTicketByQrcodeToken.
	uidString string
	// statusCode is the numeric CAS status for an unrecognised failure. It is
	// safe to surface for diagnostics; the ticket never is.
	statusCode int64
}

// AccountInfo is the public profile returned after login.
type AccountInfo struct {
	Nickname  string `json:"nickname,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
	// NativeAuth is populated only by LoginWithOfficialQR. Callers that
	// persist the session must use SaveSessionWithNativeAuth; it is never
	// printed or serialized as part of account profile JSON.
	NativeAuth *NativeAuth `json:"-"`
}

// LoginHooks control terminal/UI integration for LoginWithQR.
type LoginHooks struct {
	// OnQRCode is called for every new QR code, including refreshed codes.
	OnQRCode func(qrURL string) error
	// OnStatus is called when the poll state changes.
	OnStatus func(status QRStatus, message string)
	// PollInterval defaults to two seconds.
	PollInterval time.Duration
	// MaxQRRefresh is the number of replacement QR codes allowed after expiry.
	// The default is 3.
	MaxQRRefresh int
}

// LoginStage identifies the boundary at which the QR login failed. It lets
// frontends distinguish "the phone confirmed, but the desktop session was not
// issued" from a network error or an unconfirmed code.
type LoginStage string

const (
	LoginStageToken      LoginStage = "qr_token"
	LoginStagePoll       LoginStage = "qr_poll"
	LoginStageStatus     LoginStage = "qr_status"
	LoginStageExchange   LoginStage = "ticket_exchange"
	LoginStageAccount    LoginStage = "account_profile"
	LoginStageValidation LoginStage = "session_validation"
	LoginStageCookie     LoginStage = "session_cookie"
	// LoginStageOfficialBridge is the isolated official desktop client used as
	// the native signing/account bridge. It is never reported by the public
	// CAS flow or on hosts without an official bridge implementation.
	LoginStageOfficialBridge LoginStage = "official_bridge"
	// LoginStageNativeValidation means the official bridge confirmed login and
	// exported its session cookies, but a subsequent plain Go Drive request
	// was still rejected. It is distinct from public-CAS validation so the UI
	// can tell whether the native exchange itself produced a session.
	LoginStageNativeValidation LoginStage = "native_session_validation"
)

// ErrOfficialLoginUnavailable means the native-account bridge cannot be used
// on this host/profile. Callers may fall back to the public CAS flow.
var ErrOfficialLoginUnavailable = errors.New("quark: official native login bridge unavailable")

// LoginError is a sanitized, stage-tagged login failure. It never stores the
// QR token, service ticket, ticket-bearing URL, or Cookie. The underlying
// transport/API error remains available through errors.Unwrap/As.
type LoginError struct {
	Stage      LoginStage
	Status     int64
	Code       int
	HTTPStatus int
	Message    string
	Err        error
}

func (e *LoginError) Error() string {
	if e == nil {
		return "<nil>"
	}
	var b strings.Builder
	b.WriteString("quark login")
	if e.Stage != "" {
		b.WriteString(" [")
		b.WriteString(string(e.Stage))
		b.WriteByte(']')
	}
	if e.HTTPStatus != 0 {
		fmt.Fprintf(&b, ": HTTP %d", e.HTTPStatus)
	}
	if e.Status != 0 {
		fmt.Fprintf(&b, ": status=%d", e.Status)
	}
	if e.Code != 0 {
		fmt.Fprintf(&b, ": code=%d", e.Code)
	}
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	return b.String()
}

func (e *LoginError) Unwrap() error { return e.Err }

func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

type qrCASResponse struct {
	Status  int64  `json:"status"`
	Message string `json:"message"`
	Data    struct {
		TraceID string `json:"__trace_id__"`
		Members struct {
			Token         string `json:"token"`
			TraceID       string `json:"__trace_id__"`
			ServiceTicket string `json:"service_ticket"`
		} `json:"members"`
	} `json:"data"`
}

func (c *Client) casGET(ctx context.Context, endpoint string, q url.Values) ([]byte, error) {
	fullURL := c.opts.AuthBaseURL + endpoint
	if encoded := q.Encode(); encoded != "" {
		fullURL += "?" + encoded
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.opts.UserAgent)
	req.Header.Set("Referer", "https://pan.quark.cn/")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := c.loginClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("quark login service: %w", stripURLFromTransportError(err))
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxLoginBody))
	_ = resp.Body.Close()
	if readErr != nil {
		return nil, fmt.Errorf("read quark login response: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("quark login service returned HTTP %d", resp.StatusCode)
	}
	return body, nil
}

// stripURLFromTransportError removes net/url's *url.Error wrapper. Login URLs
// carry the one-time QR token or service ticket in their query string, so the
// default error text would otherwise leak a credential to terminal logs.
func stripURLFromTransportError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return fmt.Errorf("%s request: %w", urlErr.Op, urlErr.Err)
	}
	return err
}

// StartQRLogin requests a fresh QR login token and returns the scannable URL.
// Cookies set by the CAS service (for example _UP_SESSION) are retained by the
// client's CookieStore and sent on the subsequent poll automatically.
func (c *Client) StartQRLogin(ctx context.Context) (*QRLogin, error) {
	requestID, err := newUUIDv4()
	if err != nil {
		return nil, fmt.Errorf("generate login request id: %w", err)
	}
	q := url.Values{
		"client_id":  {c.profile.qrClientID},
		"v":          {qrVersion},
		"request_id": {requestID},
	}
	body, err := c.casGET(ctx, "/cas/ajax/getTokenForQrcodeLogin", q)
	if err != nil {
		return nil, &LoginError{Stage: LoginStageToken, Err: err}
	}
	var parsed qrCASResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, &LoginError{Stage: LoginStageToken, Err: fmt.Errorf("decode QR token response: %w", err)}
	}
	token := strings.TrimSpace(parsed.Data.Members.Token)
	if parsed.Status != qrStatusSuccess || token == "" {
		msg := trimForError(parsed.Message, 200)
		if msg == "" {
			msg = fmt.Sprintf("status=%d", parsed.Status)
		}
		return nil, &LoginError{Stage: LoginStageToken, Status: parsed.Status, Message: msg}
	}
	qrParams := url.Values{"uc_param_str": {""}, "token": {token}}
	if c.profile.qrLegacy {
		qrParams.Set("client_id", c.profile.qrClientID)
		qrParams.Set("ssb", "weblogin")
		qrParams.Set("uc_biz_str", qrBizString)
	} else {
		// The official desktop renderer obtains its platform's client_id, scan
		// URL and tid=<trace id> from its native account bridge, then adds
		// platform. The public CAS endpoint returns the same token without a
		// native __trace_id__. In that case use a local 16-hex correlation id
		// so the QR has the same shape; an official response's trace id wins.
		traceID := strings.TrimSpace(parsed.Data.TraceID)
		if traceID == "" {
			traceID = strings.TrimSpace(parsed.Data.Members.TraceID)
		}
		if traceID == "" {
			traceID = strings.ReplaceAll(requestID, "-", "")[:16]
		}
		qrParams.Set("tid", traceID)
		qrParams.Set("client_id", c.profile.qrClientID)
		qrParams.Set("uc_biz_str", qrBizString)
		qrParams.Set("platform", c.profile.qrPlatform)
	}
	qrURL := c.profile.qrURL + "?" + qrParams.Encode()
	return &QRLogin{URL: qrURL, requestID: requestID, token: token}, nil
}

// PollQRLogin performs a single poll of the QR token.
func (c *Client) PollQRLogin(ctx context.Context, qr *QRLogin) (*QRPoll, error) {
	if qr == nil || qr.token == "" || qr.requestID == "" {
		return nil, errors.New("invalid QR login session")
	}
	q := url.Values{
		"client_id":  {c.profile.qrClientID},
		"v":          {qrVersion},
		"request_id": {qr.requestID},
		"token":      {qr.token},
	}
	body, err := c.casGET(ctx, "/cas/ajax/getServiceTicketByQrcodeToken", q)
	if err != nil {
		return nil, &LoginError{Stage: LoginStagePoll, Err: err}
	}
	var parsed qrCASResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, &LoginError{Stage: LoginStagePoll, Err: fmt.Errorf("decode QR poll response: %w", err)}
	}
	msg := trimForError(parsed.Message, 200)
	switch parsed.Status {
	case qrStatusSuccess:
		ticket := strings.TrimSpace(parsed.Data.Members.ServiceTicket)
		if ticket == "" {
			return nil, &LoginError{Stage: LoginStagePoll, Status: parsed.Status, Err: errors.New("QR login confirmed but service_ticket is missing")}
		}
		return &QRPoll{Status: QRConfirmed, Message: msg, ticket: ticket}, nil
	case qrStatusWaiting:
		if msg == "" {
			msg = "waiting for scan"
		}
		return &QRPoll{Status: QRWaiting, Message: msg}, nil
	case qrStatusScanned:
		if msg == "" {
			msg = "scanned; confirm on your phone"
		}
		return &QRPoll{Status: QRScanned, Message: msg}, nil
	case qrStatusExpired:
		if msg == "" {
			msg = "QR code expired"
		}
		return &QRPoll{Status: QRExpired, Message: msg}, nil
	case qrStatusCancel:
		if msg == "" {
			msg = "login canceled on phone"
		}
		return &QRPoll{Status: QRCanceled, Message: msg}, nil
	default:
		if msg == "" {
			msg = fmt.Sprintf("status=%d", parsed.Status)
		}
		return &QRPoll{Status: QRFailed, Message: msg, statusCode: parsed.Status}, nil
	}
}

// LoginWithQR drives the complete QR flow: display a QR, poll until scanned
// and confirmed, refresh an expired code, then exchange the ticket for cookies.
func (c *Client) LoginWithQR(ctx context.Context, hooks LoginHooks) (AccountInfo, error) {
	if hooks.PollInterval <= 0 {
		hooks.PollInterval = 2 * time.Second
	}
	if hooks.MaxQRRefresh <= 0 {
		hooks.MaxQRRefresh = 3
	}
	emitStatus := func(status QRStatus, message string) {
		if hooks.OnStatus != nil {
			hooks.OnStatus(status, message)
		}
	}
	refreshes := 0
	for {
		qr, err := c.StartQRLogin(ctx)
		if err != nil {
			return AccountInfo{}, err
		}
		if hooks.OnQRCode != nil {
			if err := hooks.OnQRCode(qr.URL); err != nil {
				return AccountInfo{}, err
			}
		}
		lastStatus := QRStatus("")
		consecutiveErrors := 0
	inner:
		for {
			if err := ctx.Err(); err != nil {
				return AccountInfo{}, err
			}
			poll, err := c.PollQRLogin(ctx, qr)
			if err != nil {
				if ctx.Err() != nil {
					return AccountInfo{}, ctx.Err()
				}
				consecutiveErrors++
				if consecutiveErrors >= 3 {
					return AccountInfo{}, err
				}
				if err := sleepWithContext(ctx, hooks.PollInterval); err != nil {
					return AccountInfo{}, err
				}
				continue
			}
			consecutiveErrors = 0
			if poll.Status != lastStatus {
				lastStatus = poll.Status
				switch poll.Status {
				case QRWaiting:
					emitStatus(QRWaiting, "请使用夸克 App 扫描二维码")
				case QRScanned:
					emitStatus(QRScanned, "已扫码，请在手机上确认登录")
				}
			}
			switch poll.Status {
			case QRWaiting, QRScanned:
				if err := sleepWithContext(ctx, hooks.PollInterval); err != nil {
					return AccountInfo{}, err
				}
			case QRConfirmed:
				emitStatus(QRConfirmed, "已确认，正在换取登录会话")
				account, err := c.ExchangeTicket(ctx, poll.ticket)
				if err != nil {
					return AccountInfo{}, err
				}
				return account, nil
			case QRExpired:
				emitStatus(QRExpired, "二维码已过期，正在刷新")
				if refreshes >= hooks.MaxQRRefresh {
					return AccountInfo{}, errors.New("QR code expired too many times; please run login again")
				}
				refreshes++
				break inner
			case QRCanceled:
				emitStatus(QRCanceled, "已取消登录")
				return AccountInfo{}, errors.New("login canceled on phone")
			default:
				emitStatus(QRFailed, "登录服务返回错误: "+poll.Message)
				return AccountInfo{}, &LoginError{Stage: LoginStageStatus, Status: poll.statusCode, Message: poll.Message}
			}
		}
	}
}

func (c *Client) loginRedirectAllowed(u *url.URL) bool {
	if u == nil || u.Host == "" || u.User != nil {
		return false
	}
	if !(u.Scheme == "https" || (c.opts.AllowInsecure && u.Scheme == "http")) {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if hostMayReceiveCookies(host) {
		return true
	}
	for _, base := range []string{c.opts.DriveBaseURL, c.opts.AuthBaseURL, c.opts.PanBaseURL} {
		if parsed, err := url.Parse(base); err == nil && strings.EqualFold(parsed.Host, u.Host) {
			return true
		}
	}
	return c.opts.AllowInsecure && isLoopbackHost(host)
}

// followLoginGET follows redirects manually and merges Set-Cookie on every hop.
// Quark's account/info endpoint sets cookies on its 302, so relying on the
// default Go redirect policy would lose them or could leak them.
func (c *Client) followLoginGET(ctx context.Context, startURL string) ([]byte, error) {
	current, err := url.Parse(startURL)
	if err != nil {
		return nil, err
	}
	if !c.loginRedirectAllowed(current) {
		return nil, fmt.Errorf("refusing non-Quark login URL")
	}
	for hop := 0; hop <= maxLoginHops; hop++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current.String(), nil)
		if err != nil {
			return nil, err
		}
		if c.profile.rendererHeaders {
			// AccountInfo on a native desktop session is a first-party XHR
			// just like Drive listing: same Chromium envelope, no
			// Origin/Referer, and the same account-bound WSG headers.
			c.setAPIHeaders(req, false)
		} else {
			req.Header.Set("User-Agent", c.opts.UserAgent)
			req.Header.Set("Referer", "https://pan.quark.cn/")
			req.Header.Set("Accept", "application/json, text/plain, */*")
			c.setNativeAuthHeaders(req)
		}
		resp, err := c.loginClient.Do(req)
		if err != nil {
			return nil, stripURLFromTransportError(err)
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxLoginBody))
		contentEncoding := resp.Header.Get("Content-Encoding")
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if len(body) > 0 && contentEncoding != "" {
			body, err = decodeContentEncoding(body, contentEncoding, maxLoginBody)
			if err != nil {
				return nil, fmt.Errorf("decode account response: %w", err)
			}
		}
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			if hop == maxLoginHops {
				return nil, errors.New("too many redirects during login")
			}
			loc := resp.Header.Get("Location")
			if loc == "" {
				return nil, errors.New("login redirect missing Location")
			}
			next, err := current.Parse(loc)
			if err != nil {
				return nil, fmt.Errorf("invalid login redirect: %w", err)
			}
			if !c.loginRedirectAllowed(next) {
				return nil, errors.New("login redirect left Quark-controlled hosts")
			}
			current = next
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("account endpoint returned HTTP %d", resp.StatusCode)
		}
		return body, nil
	}
	return nil, errors.New("too many redirects during login")
}

func parseAccountInfo(body []byte) (AccountInfo, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return AccountInfo{}, fmt.Errorf("decode account info: %w", err)
	}
	if success, ok := raw["success"]; ok {
		var b bool
		if json.Unmarshal(success, &b) == nil && !b {
			var msg string
			_ = json.Unmarshal(raw["message"], &msg)
			return AccountInfo{}, fmt.Errorf("account info was rejected: %s", trimForError(msg, 200))
		}
	}
	if codeRaw, ok := raw["code"]; ok {
		if code := flexInt(codeRaw); code != 0 {
			var msg string
			_ = json.Unmarshal(raw["message"], &msg)
			return AccountInfo{}, &APIError{Code: int(code), Message: trimForError(msg, 200), Endpoint: "/account/info"}
		}
	}
	if statusRaw, ok := raw["status"]; ok {
		status := flexInt(statusRaw)
		if status != 0 && status != 200 && status != qrStatusSuccess {
			var msg string
			_ = json.Unmarshal(raw["message"], &msg)
			return AccountInfo{}, fmt.Errorf("account info status=%d: %s", status, trimForError(msg, 200))
		}
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(raw["data"], &data); err != nil || data == nil {
		return AccountInfo{}, errors.New("account info has no data object")
	}
	var acc AccountInfo
	for _, key := range []string{"nickname", "nick_name", "name"} {
		if v, ok := data[key]; ok && json.Unmarshal(v, &acc.Nickname) == nil && acc.Nickname != "" {
			break
		}
	}
	for _, key := range []string{"uid", "user_id", "id"} {
		if v, ok := data[key]; ok {
			if s, ok := rawJSONScalar(v); ok && s != "" {
				acc.UserID = s
				break
			}
		}
	}
	for _, key := range []string{"avatarUri", "avatar_url", "avatar"} {
		if v, ok := data[key]; ok && json.Unmarshal(v, &acc.AvatarURL) == nil && acc.AvatarURL != "" {
			break
		}
	}
	return acc, nil
}

func rawJSONScalar(raw json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String(), true
	}
	return "", false
}

// ExchangeTicket exchanges a service ticket for the full browser session. It
// follows account/info redirects manually, collects Set-Cookie on every hop,
// runs the cookie-flush calls used by the web client, and finally validates the
// session with a minimal drive listing request.
func (c *Client) ExchangeTicket(ctx context.Context, ticket string) (AccountInfo, error) {
	if strings.TrimSpace(ticket) == "" {
		return AccountInfo{}, &LoginError{Stage: LoginStageExchange, Err: errors.New("empty service ticket")}
	}
	u := c.opts.PanBaseURL + "/account/info?" + url.Values{"st": {ticket}, "lw": {"scan"}}.Encode()
	body, err := c.followLoginGET(ctx, u)
	if err != nil {
		return AccountInfo{}, &LoginError{Stage: LoginStageExchange, Err: fmt.Errorf("exchange login ticket: %w", err)}
	}
	account, accountErr := parseAccountInfo(body)

	// These calls gather cookies that are issued on different hosts. They are
	// best-effort; the drive listing below is the authoritative validation.
	accountQuery := url.Values{
		"fr":       {c.profile.accountFR},
		"platform": {c.profile.accountPlatform},
	}
	flushQuery := url.Values{}
	c.profile.applyDriveDefaults(flushQuery)
	bestEffort := []string{
		c.opts.AuthBaseURL + "/",
		c.opts.PanBaseURL + "/",
		c.opts.PanBaseURL + "/account/user_login_method_info?" + accountQuery.Encode(),
		c.opts.DriveBaseURL + "/1/clouddrive/auth/pc/flush?" + flushQuery.Encode(),
	}
	for _, raw := range bestEffort {
		_, _ = c.followLoginGET(ctx, raw)
	}
	if err := c.ValidateSession(ctx); err != nil {
		return AccountInfo{}, &LoginError{Stage: LoginStageValidation, Err: fmt.Errorf("login validation failed: %w", err)}
	}
	if !c.store.HasAuthCookie() {
		return AccountInfo{}, &LoginError{Stage: LoginStageCookie, Err: errors.New("login succeeded but no Quark session cookie was issued")}
	}
	if accountErr != nil {
		// The profile endpoint has returned {"success":true,"data":null} for
		// modern scan tickets even when cookies were issued. A validated Drive
		// session is authoritative: do not discard a usable login solely
		// because the optional nickname payload was absent.
		return AccountInfo{}, nil
	}
	return account, nil
}

// ValidateSession verifies the saved credentials with their issuing service.
func (c *Client) ValidateSession(ctx context.Context) error {
	if c.IsOAuth() {
		_, err := c.oauthAccountInfo(ctx)
		return err
	}
	q := driveSortQuery(rootFID, 1, listPageSize, 1, "file_type:asc,updated_at:desc")
	env, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/file/sort", q, nil)
	if err != nil {
		return err
	}
	shape := validationDataShape(env.Data)
	if shape == "absent" || shape == "null" {
		return newSessionValidationError(env, shape)
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(env.Data, &data) != nil {
		return newSessionValidationError(env, shape)
	}
	list, exists := data["list"]
	if !exists {
		return newSessionValidationError(env, shape+" without list")
	}
	if strings.TrimSpace(string(list)) == "null" {
		return newSessionValidationError(env, shape+" with null list")
	}
	var items []json.RawMessage
	if json.Unmarshal(list, &items) != nil {
		return newSessionValidationError(env, shape+" with non-array list")
	}
	return nil
}

// AccountInfo fetches the public profile for the current account.
func (c *Client) AccountInfo(ctx context.Context) (AccountInfo, error) {
	if c.IsOAuth() {
		return c.oauthAccountInfo(ctx)
	}
	accountQuery := url.Values{
		"fr":       {c.profile.accountFR},
		"platform": {c.profile.accountPlatform},
	}
	u := c.opts.PanBaseURL + "/account/info?" + accountQuery.Encode()
	body, err := c.followLoginGET(ctx, u)
	if err != nil {
		return AccountInfo{}, err
	}
	return parseAccountInfo(body)
}
