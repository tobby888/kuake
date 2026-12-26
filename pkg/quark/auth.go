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
	qrClientID      = "532"
	qrVersion       = "1.2"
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
}

// QRPoll is the result of one poll. Ticket is only set when Status is
// QRConfirmed and is unexported so callers cannot accidentally log it.
type QRPoll struct {
	Status  QRStatus
	Message string
	ticket  string
}

// AccountInfo is the public profile returned after login.
type AccountInfo struct {
	Nickname  string `json:"nickname,omitempty"`
	UserID    string `json:"user_id,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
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
		Members struct {
			Token         string `json:"token"`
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
		return nil, fmt.Errorf("quark login service: %w", err)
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

// StartQRLogin requests a fresh QR login token and returns the scannable URL.
// Cookies set by the CAS service (for example _UP_SESSION) are retained by the
// client's CookieStore and sent on the subsequent poll automatically.
func (c *Client) StartQRLogin(ctx context.Context) (*QRLogin, error) {
	requestID, err := newUUIDv4()
	if err != nil {
		return nil, fmt.Errorf("generate login request id: %w", err)
	}
	q := url.Values{
		"client_id":  {qrClientID},
		"v":          {qrVersion},
		"request_id": {requestID},
	}
	body, err := c.casGET(ctx, "/cas/ajax/getTokenForQrcodeLogin", q)
	if err != nil {
		return nil, err
	}
	var parsed qrCASResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode QR token response: %w", err)
	}
	token := strings.TrimSpace(parsed.Data.Members.Token)
	if parsed.Status != qrStatusSuccess || token == "" {
		msg := trimForError(parsed.Message, 200)
		if msg == "" {
			msg = fmt.Sprintf("status=%d", parsed.Status)
		}
		return nil, fmt.Errorf("get QR login token failed: %s", msg)
	}
	qrParams := url.Values{
		"token":        {token},
		"client_id":    {qrClientID},
		"ssb":          {"weblogin"},
		"uc_param_str": {""},
		"uc_biz_str":   {"S:custom|OPT:SAREA@0|OPT:IMMERSIVE@1|OPT:BACK_BTN_STYLE@0"},
	}
	qrURL := "https://su.quark.cn/4_eMHBJ?" + qrParams.Encode()
	return &QRLogin{URL: qrURL, requestID: requestID, token: token}, nil
}

// PollQRLogin performs a single poll of the QR token.
func (c *Client) PollQRLogin(ctx context.Context, qr *QRLogin) (*QRPoll, error) {
	if qr == nil || qr.token == "" || qr.requestID == "" {
		return nil, errors.New("invalid QR login session")
	}
	q := url.Values{
		"client_id":  {qrClientID},
		"v":          {qrVersion},
		"request_id": {qr.requestID},
		"token":      {qr.token},
	}
	body, err := c.casGET(ctx, "/cas/ajax/getServiceTicketByQrcodeToken", q)
	if err != nil {
		return nil, err
	}
	var parsed qrCASResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("decode QR poll response: %w", err)
	}
	msg := trimForError(parsed.Message, 200)
	switch parsed.Status {
	case qrStatusSuccess:
		ticket := strings.TrimSpace(parsed.Data.Members.ServiceTicket)
		if ticket == "" {
			return nil, errors.New("QR login confirmed but service_ticket is missing")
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
		return &QRPoll{Status: QRFailed, Message: msg}, nil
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
				return AccountInfo{}, fmt.Errorf("QR login failed: %s", poll.Message)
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
		req.Header.Set("User-Agent", c.opts.UserAgent)
		req.Header.Set("Referer", "https://pan.quark.cn/")
		req.Header.Set("Accept", "application/json, text/plain, */*")
		resp, err := c.loginClient.Do(req)
		if err != nil {
			return nil, err
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxLoginBody))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, readErr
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
		return AccountInfo{}, errors.New("empty service ticket")
	}
	u := c.opts.PanBaseURL + "/account/info?" + url.Values{"st": {ticket}, "lw": {"scan"}}.Encode()
	body, err := c.followLoginGET(ctx, u)
	if err != nil {
		return AccountInfo{}, fmt.Errorf("exchange login ticket: %w", err)
	}
	account, err := parseAccountInfo(body)
	if err != nil {
		return AccountInfo{}, err
	}

	// These calls gather cookies that are issued on different hosts. They are
	// best-effort; the drive listing below is the authoritative validation.
	bestEffort := []string{
		c.opts.AuthBaseURL + "/",
		c.opts.PanBaseURL + "/",
		c.opts.PanBaseURL + "/account/user_login_method_info?fr=pc&platform=pc",
		c.opts.DriveBaseURL + "/1/clouddrive/auth/pc/flush?pr=ucpro&fr=pc&uc_param_str=",
	}
	for _, raw := range bestEffort {
		_, _ = c.followLoginGET(ctx, raw)
	}
	if err := c.ValidateSession(ctx); err != nil {
		return AccountInfo{}, fmt.Errorf("login validation failed: %w", err)
	}
	if !c.store.HasAuthCookie() {
		return AccountInfo{}, errors.New("login succeeded but no Quark session cookie was issued")
	}
	return account, nil
}

// ValidateSession performs a minimal drive request to verify the saved cookies.
func (c *Client) ValidateSession(ctx context.Context) error {
	q := url.Values{}
	q.Set("pdir_fid", rootFID)
	q.Set("_page", "1")
	q.Set("_size", "1")
	q.Set("_fetch_total", "1")
	env, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/file/sort", q, nil)
	if err != nil {
		return err
	}
	if len(env.Data) == 0 {
		return errors.New("drive validation returned no data")
	}
	return nil
}

// AccountInfo fetches the public profile using the current cookies.
func (c *Client) AccountInfo(ctx context.Context) (AccountInfo, error) {
	u := c.opts.PanBaseURL + "/account/info?fr=pc&platform=pc"
	body, err := c.followLoginGET(ctx, u)
	if err != nil {
		return AccountInfo{}, err
	}
	return parseAccountInfo(body)
}
