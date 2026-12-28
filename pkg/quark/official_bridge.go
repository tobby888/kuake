//go:build darwin || windows

package quark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

// OfficialLoginAvailable reports whether the installed official desktop client
// can be used as an isolated native account bridge. It only checks for the
// executable; profile and protocol failures are reported when it is started.
func OfficialLoginAvailable() bool {
	_, err := officialClientExecutable()
	return err == nil
}

// LoginWithOfficialQR uses an isolated instance of the installed official
// desktop client for the parts that are implemented behind its native
// WirelessSecurityGuard bridge:
//
//   - native getTokenForQrcodeLogin supplies token + the genuine __trace_id__;
//   - native login(LOGIN_TYPE_QRCODE,{token}) drives scan/confirmation through
//     the account manager's QR strategy and, on success, populates the native
//     account for the isolated profile;
//   - native getUserInfo supplies the account-bound WSG headers, and the
//     official renderer refreshes the __kuus/__uus cookies from the same
//     account state; CDP only reads those values back.
//
// The official process runs with a fresh mode-0700 user-data directory and a
// loopback-only ephemeral debugging port. On return the process group is
// stopped and the temporary profile (including its cookies) is removed. The
// exported session cookie is merged into c's store and must still pass the
// ordinary Drive validation before this method reports success.
func (c *Client) LoginWithOfficialQR(ctx context.Context, hooks LoginHooks) (AccountInfo, error) {
	if c == nil || c.profile.qrLegacy {
		return AccountInfo{}, ErrOfficialLoginUnavailable
	}
	if hooks.PollInterval <= 0 {
		hooks.PollInterval = 2 * time.Second
	}
	if hooks.MaxQRRefresh <= 0 {
		hooks.MaxQRRefresh = 3
	}
	emit := func(status QRStatus, message string) {
		if hooks.OnStatus != nil {
			hooks.OnStatus(status, message)
		}
	}
	bridge, err := startOfficialBridge(ctx)
	if err != nil {
		if errors.Is(err, ErrOfficialLoginUnavailable) {
			return AccountInfo{}, err
		}
		return AccountInfo{}, &LoginError{Stage: LoginStageOfficialBridge, Err: err}
	}
	defer func() {
		if bridge != nil {
			bridge.Close()
		}
	}()
	// The renderer starts with a visitor __kuus/__uus pair. Retain only these
	// in-memory baseline values so a post-login refresh can be distinguished
	// from the visitor cookies without ever logging either value.
	guestCookies, err := bridge.allCookies(ctx)
	if err != nil {
		return AccountInfo{}, &LoginError{Stage: LoginStageOfficialBridge, Err: fmt.Errorf("native guest cookie state: %w", err)}
	}
	bridge.guestCookies = guestCookies

	refreshes := 0
	for {
		var issued officialTokenEnvelope
		if err := bridge.evaluate(ctx, `chrome.account.getTokenForQrcodeLogin()`, &issued); err != nil {
			return AccountInfo{}, &LoginError{Stage: LoginStageOfficialBridge, Err: fmt.Errorf("native QR token: %w", err)}
		}
		token := strings.TrimSpace(issued.Data.Data.Token)
		traceID := strings.TrimSpace(issued.Data.Data.TraceID)
		if issued.Code != 0 || token == "" || traceID == "" {
			msg := trimForError(issued.Msg, 160)
			return AccountInfo{}, &LoginError{Stage: LoginStageToken, Status: int64(issued.Code), Message: msg}
		}
		qrURL, err := officialQRURLFor(c.profile, token, traceID)
		if err != nil {
			return AccountInfo{}, &LoginError{Stage: LoginStageToken, Err: err}
		}
		if hooks.OnQRCode != nil {
			if err := hooks.OnQRCode(qrURL); err != nil {
				return AccountInfo{}, err
			}
		}
		emit(QRWaiting, "请使用夸克 App 扫描二维码")
		lastStatus := QRWaiting
		consecutiveErrors := 0
	inner:
		for {
			if err := ctx.Err(); err != nil {
				return AccountInfo{}, err
			}
			poll, err := bridge.pollQR(ctx, token)
			if err != nil {
				if ctx.Err() != nil {
					return AccountInfo{}, ctx.Err()
				}
				consecutiveErrors++
				if consecutiveErrors >= 3 {
					return AccountInfo{}, &LoginError{Stage: LoginStageOfficialBridge, Err: fmt.Errorf("native QR poll: %w", err)}
				}
				if err := sleepWithContext(ctx, hooks.PollInterval); err != nil {
					return AccountInfo{}, err
				}
				continue
			}
			consecutiveErrors = 0
			status, message := classifyNativePoll(poll)
			if status != lastStatus {
				lastStatus = status
				switch status {
				case QRWaiting:
					emit(status, "请使用夸克 App 扫描二维码")
				case QRScanned:
					emit(status, "已扫码，请在手机上确认登录")
				}
			}
			switch status {
			case QRWaiting, QRScanned:
				if err := sleepWithContext(ctx, hooks.PollInterval); err != nil {
					return AccountInfo{}, err
				}
			case QRConfirmed:
				emit(QRConfirmed, "已确认，正在建立官方桌面登录会话")
				cookies, observed, nativeAuth, nativeNickname, err := bridge.waitForNativeSession(ctx)
				if err != nil {
					diagnostic := bridge.nativeAccountDiagnostic(ctx)
					if cookieDiagnostic := nativeCookieDiagnostic(poll, observed); cookieDiagnostic != "" {
						if diagnostic != "" {
							diagnostic += "; "
						}
						diagnostic += cookieDiagnostic
					}
					return AccountInfo{}, &LoginError{Stage: LoginStageCookie, Message: diagnostic, Err: err}
				}
				// A/B the exact validation request through the official
				// renderer's own network stack before shutting it down: the
				// same query is sent once Go-percent-encoded and once with the
				// official axios raw `:`/`,` encoding. Chromium adds its own
				// TLS, cookie jar and injected X-U headers. Only the HTTP
				// status and numeric business code are recorded — never
				// cookies, tokens or response bodies.
				goProbeURL, axProbeURL := c.sortProbeURLs()
				probe := runOfficialRendererSortProbe(ctx, bridge, goProbeURL, axProbeURL)
				// The successful probe may itself rotate cookies. Re-read the
				// temporary profile jar after the probe so Go validates with
				// the browser's latest values. Keep the pre-probe header only
				// for the safe rotation-vs-mismatch comparison below.
				probe.PreProbeCookie, _ = nativeCookieHeader(cookies, nativeAuth.Complete())
				if latest, cookieErr := bridge.allCookies(ctx); cookieErr == nil {
					if nativeAuth.Complete() {
						if modernNativeSessionIssued(latest, bridge.guestCookies) {
							cookies = latest
						}
					} else if legacyNativeSessionIssued(latest) {
						cookies = latest
					}
				}
				// Keep this authenticated renderer alive for the validation and
				// subsequent first-party API calls: official Electron is the
				// transport that the gateway accepts. Ownership is transferred
				// to the Client only if validation succeeds.
				emit(QRConfirmed, "已确认，正在校验网盘会话")
				attached := c.attachOfficialBridge(bridge)
				acc, loginErr := c.finishOfficialLoginWithProbe(ctx, cookies, nativeAuth, nativeNickname, probe)
				if loginErr != nil {
					if attached {
						c.detachOfficialBridge()
					}
					return AccountInfo{}, loginErr
				}
				if attached {
					// The renderer jar may have rotated cookies during validation
					// or the profile call. Persist its latest values in the store
					// before the session file is written.
					if latest, cookieErr := bridge.allCookies(ctx); cookieErr == nil {
						modern := acc.NativeAuth != nil && acc.NativeAuth.Complete()
						if header, ok := nativeCookieHeader(latest, modern); ok {
							c.store.MergeHeader(header)
						}
					}
					bridge = nil // Client.Close now owns and cleans up the renderer.
				}
				return acc, nil
			case QRExpired:
				emit(QRExpired, "二维码已过期，正在刷新")
				if refreshes >= hooks.MaxQRRefresh {
					return AccountInfo{}, &LoginError{Stage: LoginStageStatus, Code: poll.Code, Message: "native QR expired too many times"}
				}
				refreshes++
				break inner
			case QRCanceled:
				emit(QRCanceled, "已取消登录")
				return AccountInfo{}, errors.New("login canceled on phone")
			default:
				emit(QRFailed, "官方客户端返回错误: "+message)
				return AccountInfo{}, &LoginError{Stage: LoginStageStatus, Code: poll.Code, Message: trimForError(message, 160)}
			}
		}
	}
}

type officialTokenEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		Status  int64  `json:"status"`
		Message string `json:"message"`
		Data    struct {
			Token   string `json:"token"`
			TraceID string `json:"__trace_id__"`
		} `json:"data"`
	} `json:"data"`
}

type officialPollEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		Status  int64           `json:"status"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"data"`
}

// officialQRURLFor builds the exact template in the official renderer's
// getScanLoginCodeUrl() for the selected desktop platform. The biz string is
// already URL-encoded in that template. macOS 7.7.5.841 is a Cloud Drive build
// (1_uNQL3 / client_id=640); the installed Windows 7.7.5.1119 main renderer
// keeps LoginConfig's non-CloudDrive branch (8_iWD15 / client_id=533), with
// platform=win. Do not silently reuse the macOS constants for Windows.
func officialQRURLFor(p desktopProfile, token, traceID string) (string, error) {
	if token == "" || traceID == "" || strings.ContainsAny(token+traceID, "\r\n") {
		return "", errors.New("native QR response missing token or trace id")
	}
	const biz = "S%3Acustom%7COPT%3ASAREA%400%7COPT%3AIMMERSIVE%401%7COPT%3ABACK_BTN_STYLE%400"
	switch p.qrPlatform {
	case "mac":
		return "https://su.quark.cn/1_uNQL3?uc_param_str=&token=" + token +
			"&tid=" + traceID + "&client_id=640&uc_biz_str=" + biz + "&platform=mac", nil
	case "win":
		return "https://su.quark.cn/8_iWD15?uc_param_str=&token=" + token +
			"&tid=" + traceID + "&client_id=533&uc_biz_str=" + biz + "&platform=win", nil
	default:
		return "", errors.New("native QR profile has no official scan template")
	}
}

// officialQRURL is the macOS template helper kept for the original tests and
// callers that only need the extracted macOS renderer shape.
func officialQRURL(token, traceID string) (string, error) {
	return officialQRURLFor(newDesktopProfile(PlatformDarwin), token, traceID)
}

func (b *officialBridge) pollQR(ctx context.Context, token string) (officialPollEnvelope, error) {
	encoded, err := json.Marshal(token)
	if err != nil {
		return officialPollEnvelope{}, errors.New("encode native token argument")
	}
	// Runtime REA on 7.7.5.841 showed that the high-level native QR strategy is
	// exposed as login(AccountLoginType.LOGIN_TYPE_QRCODE,{token}). A fresh
	// token returns 55401 (QRCodeNotConfirmed in the official ErrCode enum),
	// and a rejected token returns 55402 (QRCodeExpired). Use the high-level
	// login entry instead of assuming that the lower-level ticket RPC also
	// finalizes native account state; cookie issuance is checked separately.
	expr := "chrome.account.login(chrome.account.AccountLoginType.LOGIN_TYPE_QRCODE,{token:" + string(encoded) + "})"
	var poll officialPollEnvelope
	if err := b.evaluate(ctx, expr, &poll); err != nil {
		return officialPollEnvelope{}, err
	}
	return poll, nil
}

// classifyNativePoll maps the account namespace's codes. The official renderer
// ErrCode enum defines Success=20000, QRCodeNotConfirmed=55401 and
// QRCodeExpired=55402; the native wrapper carries success as outer code 0 and
// a pending confirmation as 55401 (observed live). There is no separate
// native "scanned" code in that enum. The legacy CAS values are accepted too.
// Numeric codes are kept on LoginError for diagnostics; unexplained states
// are not silently retried as if the phone had confirmed.
func classifyNativePoll(p officialPollEnvelope) (QRStatus, string) {
	msg := p.Msg
	if msg == "" {
		msg = p.Data.Message
	}
	switch p.Code {
	case 0, 20000, qrStatusSuccess:
		return QRConfirmed, msg
	case qrStatusWaiting, 55401:
		return QRWaiting, msg
	case qrStatusExpired, 55402:
		return QRExpired, msg
	case qrStatusScanned:
		return QRScanned, msg
	case qrStatusCancel:
		return QRCanceled, msg
	}
	return QRFailed, msg
}

type nativeCookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"`
	HTTPOnly bool    `json:"httpOnly"`
	Secure   bool    `json:"secure"`
}

type nativeCookieResult struct {
	Cookies []nativeCookie `json:"cookies"`
}

func (b *officialBridge) allCookies(ctx context.Context) ([]nativeCookie, error) {
	var result nativeCookieResult
	if err := b.call(ctx, "Network.getAllCookies", map[string]any{}, &result); err != nil {
		return nil, err
	}
	return result.Cookies, nil
}

func isLegacyLoginCookie(name string) bool {
	return name == "__puus" || name == "__pus"
}

// This is the legacy web cookie pair. Current macOS builds use the native
// pair below instead, but retain read support for accounts/profiles where the
// manager also emits it.
func legacyNativeSessionIssued(cookies []nativeCookie) bool {
	for _, c := range cookies {
		if c.Value != "" && isLegacyLoginCookie(c.Name) && strings.HasSuffix(strings.ToLower(c.Domain), "quark.cn") {
			return true
		}
	}
	return false
}

// officialNativeUser is the non-secret subset needed to recognize a completed
// native login and reproduce the three headers attached by the official
// renderer's updateRequestHeaders(). Values are kept in memory only.
type officialNativeUser struct {
	UID      string `json:"uId"`
	UIDWSG   string `json:"uid_wsg"`
	KPSWG    string `json:"kps_wg"`
	SignWG   string `json:"sign_wg"`
	VCode    string `json:"vcode"`
	Nickname string `json:"nickname"`
}

type officialNativeUserEnvelope struct {
	Code int                 `json:"code"`
	Data *officialNativeUser `json:"data"`
}

func (u officialNativeUser) auth() NativeAuth {
	return NativeAuth{KPS: u.KPSWG, Sign: u.SignWG, VCode: u.VCode}
}

func (u officialNativeUser) loggedIn() bool {
	return u.UID != "" && u.UIDWSG != ""
}

func (u officialNativeUser) authComplete() bool {
	for _, value := range []string{u.KPSWG, u.SignWG, u.VCode} {
		if value == "" || strings.ContainsAny(value, "\r\n\x00") {
			return false
		}
	}
	return true
}

// readNativeAccount mirrors the official main-process wrapper:
// account.getUserInfo({vCode: Date.now(), requireAvatarData: false}). A guest
// can receive a sign_wg/vcode for its empty identity, so only uId+uid_wsg
// identifies a completed account login.
func (b *officialBridge) readNativeAccount(ctx context.Context) (officialNativeUserEnvelope, error) {
	var envelope officialNativeUserEnvelope
	err := b.evaluate(ctx, `chrome.account.getUserInfo({vCode:Date.now(),requireAvatarData:false})`, &envelope)
	return envelope, err
}

func firstQuarkCookie(cookies []nativeCookie, name string) string {
	for _, c := range cookies {
		if c.Name != name || c.Value == "" {
			continue
		}
		domain := strings.ToLower(strings.TrimPrefix(c.Domain, "."))
		if domain == "quark.cn" || strings.HasSuffix(domain, ".quark.cn") {
			return c.Value
		}
	}
	return ""
}

// modernNativeSessionIssued recognizes the current macOS auth pair. The
// official renderer uses __kuus (account-bound encrypted material) and __uus
// together with X-U-KPS-WG / X-U-SIGN-WG / X-U-VCODE. Both cookies exist in a
// fresh visitor profile, so a login is only accepted after both values have
// been refreshed relative to the captured guest baseline.
func modernNativeSessionIssued(cookies, guest []nativeCookie) bool {
	kuus, uus := firstQuarkCookie(cookies, "__kuus"), firstQuarkCookie(cookies, "__uus")
	if kuus == "" || uus == "" {
		return false
	}
	return kuus != firstQuarkCookie(guest, "__kuus") && uus != firstQuarkCookie(guest, "__uus")
}

func nativeSessionReady(cookies, guest []nativeCookie) bool {
	return legacyNativeSessionIssued(cookies) || modernNativeSessionIssued(cookies, guest)
}

// waitForNativeSession waits for the official account manager and renderer to
// finish the post-confirmation transition. On current macOS builds the native
// account is authoritative; its getUserInfo() fields and renderer-refreshed
// __kuus/__uus cookies are the session. __puus/__pus is only a legacy fallback.
func (b *officialBridge) waitForNativeSession(ctx context.Context) ([]nativeCookie, []nativeCookie, *NativeAuth, string, error) {
	waitCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	nudged := false
	var observed []nativeCookie
	var lastReadErr, lastUserErr error
	var user officialNativeUser
	haveUser := false
	for {
		cookies, cookieErr := b.allCookies(waitCtx)
		if cookieErr == nil {
			observed, lastReadErr = cookies, nil
			if legacyNativeSessionIssued(cookies) {
				return cookies, cookies, nil, "", nil
			}
		} else {
			lastReadErr = cookieErr
		}

		// Keep asking the native account until it reports the logged-in
		// identity and all three request-signing fields.
		if !user.loggedIn() || !user.authComplete() {
			if envelope, err := b.readNativeAccount(waitCtx); err == nil {
				lastUserErr = nil
				if envelope.Code == 0 && envelope.Data != nil {
					user = *envelope.Data
				}
			} else {
				lastUserErr = err
			}
		}
		haveUser = user.loggedIn()
		if cookieErr == nil && haveUser && user.authComplete() && modernNativeSessionIssued(cookies, b.guestCookies) {
			auth := user.auth()
			return cookies, cookies, &auth, user.Nickname, nil
		}

		if cookieErr == nil && !nudged {
			// Ask the native manager to publish pending account state, then
			// persist the renderer-updated cookie jar. These calls are only a
			// nudge; user/auth/cookie checks above decide success.
			var ignored any
			_ = b.evaluate(waitCtx, `(chrome.account.refreshAccountInfo(),(quantum.cookies&&quantum.cookies.flushStore&&quantum.cookies.flushStore()),true)`, &ignored)
			nudged = true
		}
		if err := sleepWithContext(waitCtx, 250*time.Millisecond); err != nil {
			if ctx.Err() != nil {
				return nil, observed, nil, "", ctx.Err()
			}
			switch {
			case lastReadErr != nil && len(observed) == 0:
				return nil, observed, nil, "", fmt.Errorf("native cookie readback failed: %w", lastReadErr)
			case !haveUser:
				if lastUserErr != nil {
					return nil, observed, nil, "", fmt.Errorf("native client confirmed the QR but getUserInfo could not be read: %w", lastUserErr)
				}
				return nil, observed, nil, "", errors.New("native client confirmed the QR but getUserInfo did not populate an account")
			case !user.authComplete():
				return nil, observed, nil, "", errors.New("native account is populated but its WSG request headers are incomplete")
			case !modernNativeSessionIssued(observed, b.guestCookies):
				return nil, observed, nil, "", errors.New("native account is populated but the renderer did not refresh __kuus/__uus")
			default:
				return nil, observed, nil, "", errors.New("official native session did not become ready")
			}
		}
	}
}

func safeDiagnosticName(s string, max int) string {
	if len(s) == 0 || len(s) > max {
		return ""
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' || r == '@' {
			continue
		}
		return ""
	}
	return s
}

// nativeFieldNames returns only the JSON member names, never their values.
// Native success payloads may carry service tickets or account material.
func nativeFieldNames(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return nil
	}
	names := make([]string, 0, len(object))
	for name := range object {
		if safe := safeDiagnosticName(name, 48); safe != "" {
			names = append(names, safe)
		}
	}
	sort.Strings(names)
	return names
}

// nativeCookieDiagnostic contains only numeric native statuses, JSON field
// names and cookie names/domains. Values (tokens, tickets, cookies) never enter
// this string, the TUI or logs.
func nativeCookieDiagnostic(p officialPollEnvelope, cookies []nativeCookie) string {
	parts := []string{
		fmt.Sprintf("native code=%d", p.Code),
		fmt.Sprintf("data.status=%d", p.Data.Status),
	}
	if fields := nativeFieldNames(p.Data.Data); len(fields) > 0 {
		parts = append(parts, "fields="+strings.Join(fields, ","))
	} else {
		parts = append(parts, "fields=none")
	}
	names := make([]string, 0, len(cookies))
	seen := make(map[string]bool)
	for _, c := range cookies {
		name := safeDiagnosticName(c.Name, 40)
		domain := safeDiagnosticName(c.Domain, 80)
		if name == "" || domain == "" {
			continue
		}
		label := name + "@" + domain
		if !seen[label] {
			seen[label] = true
			names = append(names, label)
		}
	}
	sort.Strings(names)
	if len(names) > 16 {
		parts = append(parts, fmt.Sprintf("cookies=%s(+%d)", strings.Join(names[:16], ","), len(names)-16))
	} else if len(names) > 0 {
		parts = append(parts, "cookies="+strings.Join(names, ","))
	} else {
		parts = append(parts, "cookies=none")
	}
	return strings.Join(parts, "; ")
}

// nativeAccountDiagnostic reports which security/account fields the official
// manager has populated, without returning any of their values. It is only
// collected after confirmation succeeded but the cookie jar had no session.
func (b *officialBridge) nativeAccountDiagnostic(ctx context.Context) string {
	checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var envelope struct {
		Code int                        `json:"code"`
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := b.evaluate(checkCtx, `chrome.account.getUserInfo({vCode:Date.now(),requireAvatarData:false})`, &envelope); err != nil {
		return "nativeUserInfo=unavailable"
	}
	populated := make([]string, 0, 6)
	for _, name := range []string{"kps_wg", "service_ticket", "sign_wg", "uId", "uid_wsg", "vcode"} {
		raw, exists := envelope.Data[name]
		if !exists {
			continue
		}
		var value string
		if json.Unmarshal(raw, &value) == nil && value != "" {
			populated = append(populated, name)
		}
	}
	if len(populated) == 0 {
		return fmt.Sprintf("nativeUserInfo.code=%d; populated=none", envelope.Code)
	}
	return fmt.Sprintf("nativeUserInfo.code=%d; populated=%s", envelope.Code, strings.Join(populated, ","))
}

// nativeCookieHeader selects first-party cookies from the temporary official
// profile. A native session requires the refreshed __kuus/__uus pair; the
// legacy web path requires __puus/__pus and excludes the visitor pair.
func nativeCookieHeader(cookies []nativeCookie, modern bool) (string, bool) {
	seen := make(map[string]bool)
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c.Name == "" || c.Value == "" {
			continue
		}
		if !modern && (c.Name == "__kuus" || c.Name == "__uus") {
			continue
		}
		if modern {
			// Chromium only sends cookies whose Domain and Path match the
			// request host. The captured Drive request carried exactly
			// __kuus and __uus (.quark.cn); ctoken belongs to pan.quark.cn
			// and tracking cookies belong to other subdomains. Forwarding
			// those extra cookies to drive-pc.quark.cn does not match the
			// official renderer and is rejected by its safe filter.
			if !nativeCookieDomainMatches(c.Domain, "drive-pc.quark.cn") || !nativeCookiePathMatches(c.Path, "/1/clouddrive/file/sort") {
				continue
			}
		} else if !nativeCookieDomainMatches(c.Domain, "pan.quark.cn") && !nativeCookieDomainMatches(c.Domain, "drive-pc.quark.cn") {
			continue
		}
		if seen[c.Name] {
			continue
		}
		if strings.ContainsAny(c.Name+c.Value, ";\r\n") {
			continue
		}
		seen[c.Name] = true
		parts = append(parts, c.Name+"="+c.Value)
	}
	if modern {
		if !seen["__kuus"] || !seen["__uus"] {
			return "", false
		}
	} else {
		if !seen["__puus"] && !seen["__pus"] {
			return "", false
		}
	}
	return strings.Join(parts, "; "), true
}

func nativeCookieDomainMatches(domain, host string) bool {
	d := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(domain), "."))
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if d == "" || h == "" {
		return false
	}
	return h == d || strings.HasSuffix(h, "."+d)
}

func nativeCookiePathMatches(path, requestPath string) bool {
	p := path
	if p == "" {
		p = "/"
	}
	if p == "/" {
		return true
	}
	return requestPath == p || strings.HasPrefix(requestPath, strings.TrimSuffix(p, "/")+"/")
}

// sortProbeURLs builds the exact Drive listing URL used by ValidateSession,
// twice: once with Go's url.Values encoding and once with the axios default
// serializer the official renderer uses (raw `:` `,` `$` `[` `]`, spaces as
// `+`). The pair isolates query-encoding differences at the gateway.
func (c *Client) sortProbeURLs() (goEncoded, axiosRaw string) {
	q := driveSortQuery(rootFID, 1, listPageSize, 1, "file_type:asc,updated_at:desc")
	c.profile.applyDriveDefaults(q)
	base := strings.TrimRight(c.opts.DriveBaseURL, "/") + "/1/clouddrive/file/sort"
	return base + "?" + q.Encode(), base + "?" + encodeQueryAxios(q)
}

// officialRendererSortProbe runs the validation request through an XHR in
// the official renderer, which uses Chromium's network stack and the
// temporary profile's cookie jar. A first-party response may be encrypted
// with the native X-U-Content-Encoding: wg mechanism; like the official
// decryptResponseInterceptor, this probe asks chrome.quarkBizPrivate to
// decrypt the body and reads only the numeric business code. It never
// returns response text, headers' values other than fixed enc/content-type
// labels, or any cookie/X-U value. Failures to run the probe are reported as
// "error" and never fail the login itself.
//
// Format example:
//
//	rendererCompare[goenc=http200/len=1234/enc=wg/ct=json/ce=br/code0/dec=ok axraw=http200/len=90/enc=none/ct=json/ce=none/code14007/dec=skipped]
//
// A synthetic XHR may see blank x-u-kps-wg/x-u-sign-wg/x-u-vcode (confirmed
// on a guest probe); therefore a 401/31001 here is supplementary only.
type rendererProbeResult struct {
	Summary string
	// Success is true when at least one probe response was HTTP 200 with
	// business code 0. Only then may Headers be trusted for adoption.
	Success bool
	// Headers holds the lower-case headers observed by Chromium on the first
	// probe request. Values are session-secret material and are never logged
	// by probe formatting.
	Headers map[string]string
	// PreProbeCookie is the Go-derived Cookie header before the probe ran.
	// It is used only to distinguish a probe-response rotation from a
	// header-filter mismatch when comparing captured headers.
	PreProbeCookie string
}

func officialRendererSortProbe(ctx context.Context, b *officialBridge, goEncodedURL, axiosRawURL string) string {
	return runOfficialRendererSortProbe(ctx, b, goEncodedURL, axiosRawURL).Summary
}

func runOfficialRendererSortProbe(ctx context.Context, b *officialBridge, goEncodedURL, axiosRawURL string) rendererProbeResult {
	var result rendererProbeResult
	if b == nil || goEncodedURL == "" || axiosRawURL == "" {
		return result
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Clear the temporary profile cache first: a code-0 probe must come from
	// a real network exchange, not from a cached response the official app
	// fetched earlier. Then enable Network events so the outgoing Chromium
	// headers of that probe can be observed without printing their values.
	_ = b.call(probeCtx, "Network.clearBrowserCache", map[string]any{}, nil)
	_ = b.call(probeCtx, "Network.enable", map[string]any{}, nil)
	_ = b.call(probeCtx, "Network.setCacheDisabled", map[string]any{"cacheDisabled": true}, nil)
	_ = b.call(probeCtx, "Network.setBypassServiceWorker", map[string]any{"bypass": true}, nil)
	var probeMu sync.Mutex
	probeURLs := make(map[string]string)
	probeHeaders := make(map[string]map[string]string)
	probeCached := make(map[string]bool)
	b.onEvent = func(method string, params json.RawMessage) {
		switch method {
		case "Network.requestWillBeSent":
			var ev struct {
				RequestID string `json:"requestId"`
				Request   struct {
					URL string `json:"url"`
				} `json:"request"`
			}
			if json.Unmarshal(params, &ev) != nil || ev.RequestID == "" {
				return
			}
			if ev.Request.URL == goEncodedURL || ev.Request.URL == axiosRawURL {
				probeMu.Lock()
				probeURLs[ev.RequestID] = ev.Request.URL
				probeMu.Unlock()
			}
		case "Network.requestWillBeSentExtraInfo":
			var ev struct {
				RequestID string            `json:"requestId"`
				Headers   map[string]string `json:"headers"`
			}
			if json.Unmarshal(params, &ev) != nil || ev.RequestID == "" || len(ev.Headers) == 0 {
				return
			}
			probeMu.Lock()
			_, wanted := probeURLs[ev.RequestID]
			if wanted {
				lower := make(map[string]string, len(ev.Headers))
				for k, v := range ev.Headers {
					lower[strings.ToLower(k)] = v
				}
				probeHeaders[ev.RequestID] = lower
			}
			probeMu.Unlock()
		case "Network.requestServedFromCache":
			var ev struct {
				RequestID string `json:"requestId"`
			}
			if json.Unmarshal(params, &ev) == nil && ev.RequestID != "" {
				probeMu.Lock()
				if _, wanted := probeURLs[ev.RequestID]; wanted {
					probeCached[ev.RequestID] = true
				}
				probeMu.Unlock()
			}
		case "Network.responseReceived":
			var ev struct {
				RequestID string `json:"requestId"`
				Response  struct {
					FromDiskCache     bool `json:"fromDiskCache"`
					FromPrefetchCache bool `json:"fromPrefetchCache"`
					FromServiceWorker bool `json:"fromServiceWorker"`
				} `json:"response"`
			}
			if json.Unmarshal(params, &ev) == nil && ev.RequestID != "" {
				probeMu.Lock()
				if _, wanted := probeURLs[ev.RequestID]; wanted {
					if ev.Response.FromDiskCache || ev.Response.FromPrefetchCache || ev.Response.FromServiceWorker {
						probeCached[ev.RequestID] = true
					}
				}
				probeMu.Unlock()
			}
		}
	}
	defer func() { b.onEvent = nil }()
	headersForURL := func(rawURL string) map[string]string {
		probeMu.Lock()
		defer probeMu.Unlock()
		for id, url := range probeURLs {
			if url == rawURL && !probeCached[id] {
				if h, ok := probeHeaders[id]; ok && len(h) > 0 {
					return h
				}
			}
		}
		return nil
	}
	cachedForURL := func(rawURL string) bool {
		probeMu.Lock()
		defer probeMu.Unlock()
		seen := false
		for id, url := range probeURLs {
			if url == rawURL {
				seen = true
				if probeCached[id] {
					return true
				}
			}
		}
		return seen && false
	}
	labels := [2]string{"goenc", "axraw"}
	urls := [2]string{goEncodedURL, axiosRawURL}
	parts := make([]string, 0, 2)
	for i, rawURL := range urls {
		var out struct {
			Status int    `json:"status"`
			Len    int    `json:"len"`
			Enc    string `json:"enc"`
			CT     string `json:"ct"`
			CE     string `json:"ce"`
			Code   string `json:"code"`
			Dec    string `json:"dec"`
		}
		expression := fmt.Sprintf(`new Promise(function(resolve){
  function normCT(){var v=String(x.getResponseHeader("content-type")||"").toLowerCase();if(v.indexOf("json")>=0)return"json";if(v.indexOf("html")>=0)return"html";return v===""?"none":"other";}
  function normCE(){var v=String(x.getResponseHeader("content-encoding")||"").toLowerCase();return v===""?"none":(v==="gzip"||v==="br"||v==="zstd"||v==="deflate"?v:"other");}
  function normXU(){var v=String(x.getResponseHeader("x-u-content-encoding")||"").toLowerCase();return v==="wg"?"wg":(v===""?"none":"other");}
  function done(status,len,enc,ct,ce,code,dec){resolve({status:status,len:len,enc:enc,ct:ct,ce:ce,code:code,dec:dec});}
  try{
    var x=new XMLHttpRequest();
    x.open("GET",%s,true);
    x.withCredentials=true;
    x.setRequestHeader("Accept","application/json, text/plain, */*");
    function finish(text,dec){
      text=String(text||"");
      var code="none";
      try{var j=JSON.parse(text);if(j&&j.code!==undefined)code=String(j.code);}catch(e){}
      if(text.length===0)code="empty";
      done(x.status,text.length,normXU(),normCT(),normCE(),code,dec);
    }
    x.onload=function(){
      var enc=normXU();
      var text=String(x.responseText||"");
      if(enc==="wg"&&window.chrome&&chrome.quarkBizPrivate&&chrome.quarkBizPrivate.encryptOrDecrypt){
        Promise.resolve().then(function(){return chrome.quarkBizPrivate.encryptOrDecrypt({encrypt:false,data:text});}).then(function(d){finish(String(d||""),"ok");}).catch(function(){done(x.status,text.length,"wg",normCT(),normCE(),"decrypt-error","error");});
      }else{finish(text,enc==="wg"?"unavailable":"skipped");}
    };
    x.onerror=function(){done(-1,0,"none","none","none","none","xhr-error");};
    x.ontimeout=function(){done(-1,0,"none","none","none","none","xhr-timeout");};
    x.send();
  }catch(e){done(-1,0,"none","none","none","none","xhr-exception");}
})`, strconv.Quote(rawURL))
		if err := b.evaluate(probeCtx, expression, &out); err != nil {
			parts = append(parts, labels[i]+"=error")
			continue
		}
		enc := sanitizeProbeLabel(out.Enc, 12)
		ct := sanitizeProbeLabel(out.CT, 12)
		ce := sanitizeProbeLabel(out.CE, 12)
		code := sanitizeProbeLabel(out.Code, 16)
		dec := sanitizeProbeLabel(out.Dec, 12)
		cacheLabel := "none"
		if cachedForURL(rawURL) {
			cacheLabel = "hit"
		}
		parts = append(parts, fmt.Sprintf("%s=http%d/len=%d/enc=%s/ct=%s/ce=%s/code=%s/dec=%s/cache=%s", labels[i], out.Status, out.Len, enc, ct, ce, code, dec, cacheLabel))
		if out.Status == 200 && out.Code == "0" && cacheLabel == "none" {
			result.Success = true
		}
		if result.Headers == nil && cacheLabel == "none" {
			if captured := headersForURL(rawURL); captured != nil {
				result.Headers = captured
			}
		}
	}
	result.Summary = "rendererCompare[" + strings.Join(parts, " ") + "]"
	return result
}

func validHeaderValue(s string, max int) bool {
	return s != "" && len(s) <= max && !strings.ContainsAny(s, "\r\n\x00")
}

func sanitizeProbeLabel(s string, max int) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('x')
		}
		if b.Len() >= max {
			break
		}
	}
	if b.Len() == 0 {
		return "none"
	}
	return b.String()
}

func (c *Client) finishOfficialLogin(ctx context.Context, cookies []nativeCookie, nativeAuth *NativeAuth, nativeNickname, probeDiag string) (AccountInfo, error) {
	return c.finishOfficialLoginWithProbe(ctx, cookies, nativeAuth, nativeNickname, rendererProbeResult{Summary: probeDiag})
}

func (c *Client) finishOfficialLoginWithProbe(ctx context.Context, cookies []nativeCookie, nativeAuth *NativeAuth, nativeNickname string, probe rendererProbeResult) (AccountInfo, error) {
	modern := nativeAuth.Complete()
	header, ok := nativeCookieHeader(cookies, modern)
	if !ok {
		return AccountInfo{}, &LoginError{Stage: LoginStageCookie, Err: errors.New("native profile contained no usable session cookies")}
	}
	probeDiag := probe.Summary
	var originalAuth NativeAuth
	hasOriginalAuth := nativeAuth != nil && nativeAuth.Complete()
	if hasOriginalAuth {
		originalAuth = *nativeAuth
	}
	adoptedAuth := false
	// Compare the gocopy of the session material against the headers that
	// Chromium actually sent on the successful probe request. Do not reveal
	// values; only fixed match/diff/none labels leave this block. If the
	// browser sent different (still valid) values, adopt those exact values
	// for Go's validation request because that request just succeeded.
	if probe.Success && len(probe.Headers) > 0 {
		capturedCookie, hasCookie := probe.Headers["cookie"]
		capturedKPS := probe.Headers["x-u-kps-wg"]
		capturedSign := probe.Headers["x-u-sign-wg"]
		capturedVCode := probe.Headers["x-u-vcode"]
		cookieState := "none"
		if hasCookie && validHeaderValue(capturedCookie, 8192) && strings.Contains(capturedCookie, "=") {
			switch {
			case capturedCookie == header:
				cookieState = "match"
			case probe.PreProbeCookie != "" && header != probe.PreProbeCookie:
				// The probe response rotated cookies after the captured
				// request. Keep the newer jar values instead of reverting to
				// the pre-response snapshot.
				cookieState = "rotated"
			default:
				cookieState = "diff"
				header = capturedCookie
			}
		}
		xuState := "none"
		if validHeaderValue(capturedKPS, 8192) && validHeaderValue(capturedSign, 8192) && validHeaderValue(capturedVCode, 8192) {
			xuState = "diff"
			if nativeAuth != nil && capturedKPS == nativeAuth.KPS && capturedSign == nativeAuth.Sign && capturedVCode == nativeAuth.VCode {
				xuState = "match"
			} else {
				nativeAuth = &NativeAuth{KPS: capturedKPS, Sign: capturedSign, VCode: capturedVCode}
				modern = true
				adoptedAuth = true
			}
		}
		uaState := "none"
		if ua, ok := probe.Headers["user-agent"]; ok && ua != "" {
			uaState = "diff"
			if ua == c.opts.UserAgent {
				uaState = "match"
			} else if validHeaderValue(ua, 1024) {
				// The browser UA is the exact value just accepted by the
				// gateway; use it for subsequent Go requests as well.
				c.opts.UserAgent = ua
			}
		}
		if probeDiag == "" {
			probeDiag = "rendererCompare[headers=observed]"
		}
		probeDiag += fmt.Sprintf(" compare[ck=%s xu=%s ua=%s]", cookieState, xuState, uaState)
	}
	c.store.MergeHeader(header)
	if modern {
		c.nativeAuth = *nativeAuth
		// The renderer only exports opaque kps_wg plus __kuus/__uus cookies.
		// Recover the ticket/uid/member type in this process too; otherwise
		// official-bridge sessions cannot refresh their short-lived cookies
		// until the next NewClient reload.
		c.recoverNativeAuthSecrets()
		if c.store.Get("__kuus") == "" || c.store.Get("__uus") == "" {
			return AccountInfo{}, &LoginError{Stage: LoginStageCookie, Err: errors.New("native __kuus/__uus cookies were not accepted by the local store")}
		}
	} else if !c.store.HasAuthCookie() {
		return AccountInfo{}, &LoginError{Stage: LoginStageCookie, Err: errors.New("native session cookie was not accepted by the local store")}
	}
	if err := c.ValidateSession(ctx); err != nil {
		// If adopting the probe's X-U values changed the request and the gateway
		// still rejects it with 403/14007, retry once with the original native
		// account values. This guards against a probe header capture that came
		// from a cached/other request while the official store signature differs.
		var apiErr *APIError
		if adoptedAuth && hasOriginalAuth && errors.As(err, &apiErr) && apiErr.HTTPStatus == http.StatusForbidden && apiErr.Code == 14007 {
			c.nativeAuth = originalAuth
			c.recoverNativeAuthSecrets()
			if retryErr := c.ValidateSession(ctx); retryErr == nil {
				probeDiag += " retry=orig-ok"
				err = nil
			} else {
				probeDiag += " retry=orig-fail"
			}
		}
		if err != nil {
			return AccountInfo{}, &LoginError{Stage: LoginStageNativeValidation, Message: probeDiag, Err: fmt.Errorf("native login validation failed: %w", err)}
		}
	}
	// Nickname/avatar are optional; a successful Drive listing is authoritative.
	profileCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	account, _ := c.AccountInfo(profileCtx)
	if account.Nickname == "" {
		account.Nickname = nativeNickname
	}
	account.NativeAuth = c.NativeAuth()
	return account, nil
}

// --- Minimal Chrome DevTools Protocol client over the loopback WebSocket ---

type officialBridge struct {
	cmd     *exec.Cmd
	ws      *websocket.Conn
	profile string
	port    int
	nextID  int
	// guestCookies is an in-memory baseline only; never logged or persisted.
	guestCookies []nativeCookie
	// onEvent optionally observes unrelated CDP events while callOnce waits
	// for its response id. Login diagnostics use it to capture request
	// headers; it must never log values.
	onEvent func(method string, params json.RawMessage)
	// profileFallback is true when the standard private temp/cache/config
	// directories were not writable and the executable directory was used.
	profileFallback bool
}

var errBridgeTransport = errors.New("native bridge transport error")

func (b *officialBridge) call(ctx context.Context, method string, params any, out any) error {
	for attempt := 0; attempt < 2; attempt++ {
		if b.ws == nil {
			if b.port == 0 {
				return errors.New("native bridge is not connected")
			}
			ws, err := b.connectRenderer(ctx, b.port)
			if err != nil {
				return err
			}
			b.ws = ws
		}
		err := b.callOnce(ctx, method, params, out)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, errBridgeTransport) || attempt == 1 {
			return err
		}
		// A native account-state transition may reload the renderer and close
		// its DevTools socket. Reconnect to the same loopback debugging port;
		// the calls used here (getAllCookies and native account reads) are
		// idempotent.
		_ = b.ws.Close()
		b.ws = nil
	}
	return errors.New("native bridge reconnect failed")
}

func (b *officialBridge) callOnce(ctx context.Context, method string, params any, out any) error {
	if b.ws == nil {
		return fmt.Errorf("%w: not connected", errBridgeTransport)
	}
	b.nextID++
	id := b.nextID
	deadline := time.Now().Add(15 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := b.ws.SetDeadline(deadline); err != nil {
		return fmt.Errorf("%w: scheduling failed", errBridgeTransport)
	}
	request := struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
		Params any    `json:"params"`
	}{id, method, params}
	if err := websocket.JSON.Send(b.ws, request); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%w: send failed: %s", errBridgeTransport, errorClass(err))
	}
	for {
		var response struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := websocket.JSON.Receive(b.ws, &response); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("%w: receive failed: %s", errBridgeTransport, errorClass(err))
		}
		if response.ID != id {
			if b.onEvent != nil && response.Method != "" {
				b.onEvent(response.Method, response.Params)
			}
			continue // unrelated CDP event or response
		}
		if response.Error != nil {
			return fmt.Errorf("native bridge %s failed (%d)", method, response.Error.Code)
		}
		if out == nil || len(response.Result) == 0 {
			return nil
		}
		if err := json.Unmarshal(response.Result, out); err != nil {
			return fmt.Errorf("native bridge %s returned an unexpected shape", method)
		}
		return nil
	}
}

func (b *officialBridge) evaluate(ctx context.Context, expression string, out any) error {
	var result struct {
		Result struct {
			Type             string          `json:"type"`
			Subtype          string          `json:"subtype"`
			Value            json.RawMessage `json:"value"`
			ExceptionDetails json.RawMessage `json:"exceptionDetails"`
		} `json:"result"`
	}
	params := map[string]any{
		"expression":    expression,
		"awaitPromise":  true,
		"returnByValue": true,
		"userGesture":   false,
	}
	if err := b.call(ctx, "Runtime.evaluate", params, &result); err != nil {
		return err
	}
	if len(result.Result.ExceptionDetails) != 0 || result.Result.Subtype == "error" {
		return errors.New("native account bridge rejected the call")
	}
	if out == nil || len(result.Result.Value) == 0 {
		return nil
	}
	if err := json.Unmarshal(result.Result.Value, out); err != nil {
		return errors.New("native account bridge returned an unexpected value")
	}
	return nil
}

// configureInjectedSession prepares a fresh guest official renderer to act
// as an authenticated API transport: cookies from the saved Quark session are
// installed in Chromium's jar for .quark.cn and the saved native WSG fields
// override the guest add-on headers via CDP extra headers (verified on a fresh
// bridge: injected cookies and X-U values appear on the wire).
func (b *officialBridge) configureInjectedSession(ctx context.Context, store *CookieStore, auth NativeAuth) error {
	if err := b.call(ctx, "Network.enable", map[string]any{}, nil); err != nil {
		return err
	}
	_ = b.call(ctx, "Network.setCacheDisabled", map[string]any{"cacheDisabled": true}, nil)
	_ = b.call(ctx, "Network.setBypassServiceWorker", map[string]any{"bypass": true}, nil)
	if store != nil {
		for _, kv := range ParseCookieHeader(store.Header()) {
			name, value := kv[0], kv[1]
			if name == "" || strings.ContainsAny(name+value, ";\r\n\x00") {
				continue
			}
			if err := b.call(ctx, "Network.setCookie", map[string]any{
				"name": name, "value": value, "domain": ".quark.cn", "path": "/",
			}, nil); err != nil {
				return fmt.Errorf("install bridge cookie: %w", err)
			}
		}
	}
	headers := map[string]string{}
	if auth.Complete() {
		headers["X-U-KPS-WG"] = auth.KPS
		headers["X-U-SIGN-WG"] = auth.Sign
		headers["X-U-VCODE"] = auth.VCode
	}
	if err := b.call(ctx, "Network.setExtraHTTPHeaders", map[string]any{"headers": headers}, nil); err != nil {
		return fmt.Errorf("install bridge request headers: %w", err)
	}
	return nil
}

// fetchXHR executes one first-party JSON API request inside the official
// renderer's Chromium networking stack. Chromium supplies its own browser
// headers, TLS/HTTP2 implementation and native X-U header interception; JS
// only sets the axios-compatible Accept and optional JSON Content-Type.
func (b *officialBridge) fetchXHR(ctx context.Context, method, rawURL string, body []byte, contentType string) (int, []byte, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, nil, "", err
	}
	payload := struct {
		Method      string  `json:"method"`
		URL         string  `json:"url"`
		Body        *string `json:"body"`
		ContentType string  `json:"contentType"`
	}{Method: method, URL: rawURL, ContentType: contentType}
	if body != nil {
		s := string(body)
		payload.Body = &s
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, "", fmt.Errorf("encode bridge request: %w", err)
	}
	expression := fmt.Sprintf(`new Promise(function(resolve){
  var p=%s;
  try{
    var x=new XMLHttpRequest();
    x.open(p.method,p.url,true);
    x.withCredentials=true;
    x.setRequestHeader("Accept","application/json, text/plain, */*");
    if(p.contentType)x.setRequestHeader("Content-Type",p.contentType);
    x.onload=function(){
      var enc=String(x.getResponseHeader("x-u-content-encoding")||"").toLowerCase();
      var text=String(x.responseText||"");
      var ct=String(x.getResponseHeader("content-type")||"");
      function done(t){resolve({status:x.status,body:String(t||""),ct:ct,err:""});}
      if(enc==="wg"){
        if(window.chrome&&chrome.quarkBizPrivate&&chrome.quarkBizPrivate.encryptOrDecrypt){
          Promise.resolve().then(function(){return chrome.quarkBizPrivate.encryptOrDecrypt({encrypt:false,data:text});}).then(function(d){done(d);}).catch(function(){resolve({status:-2,body:"",ct:"",err:"decrypt"});});
        }else{resolve({status:-2,body:"",ct:"",err:"decrypt-unavailable"});}
      }else{done(text);}
    };
    x.onerror=function(){resolve({status:-1,body:"",ct:"",err:"xhr-error"})};
    x.ontimeout=function(){resolve({status:-1,body:"",ct:"",err:"xhr-timeout"})};
    x.send(p.body);
  }catch(e){resolve({status:-1,body:"",ct:"",err:"xhr-exception"})}
})`, encoded)
	var out struct {
		Status int    `json:"status"`
		Body   string `json:"body"`
		CT     string `json:"ct"`
		Err    string `json:"err"`
	}
	if err := b.evaluate(ctx, expression, &out); err != nil {
		return 0, nil, "", err
	}
	if out.Status < 0 {
		kind := strings.TrimSpace(out.Err)
		if kind == "" {
			kind = "xhr-error"
		}
		return 0, nil, "", fmt.Errorf("official renderer XHR failed: %s", kind)
	}
	return out.Status, []byte(out.Body), out.CT, nil
}

// syncCookies copies the official renderer's current first-party cookie jar
// back into the Go CookieStore. It is called after bridge XHRs so rotated
// __kuus/__uus values also reach session files and 401 retries.
func (b *officialBridge) syncCookies(ctx context.Context, store *CookieStore, modern bool) bool {
	if store == nil {
		return false
	}
	all, err := b.allCookies(ctx)
	if err != nil {
		return false
	}
	header, ok := nativeCookieHeader(all, modern)
	if !ok {
		return false
	}
	return store.MergeHeader(header)
}

func newOfficialBrowserBridge(ctx context.Context, store *CookieStore, auth NativeAuth) (browserBridge, error) {
	if !OfficialLoginAvailable() {
		return nil, ErrOfficialLoginUnavailable
	}
	bridge, err := startOfficialBridge(ctx)
	if err != nil {
		return nil, err
	}
	if err := bridge.configureInjectedSession(ctx, store, auth); err != nil {
		bridge.Close()
		return nil, err
	}
	return bridge, nil
}

func errorClass(err error) string {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, net.ErrClosed) {
		return "closed"
	}
	return "io error"
}

func startOfficialBridge(ctx context.Context) (*officialBridge, error) {
	executable, err := officialClientExecutable()
	if err != nil {
		return nil, err
	}
	profile, profileFallback, err := createOfficialProfileDir()
	if err != nil {
		return nil, err
	}
	// A random loopback port is selected by Chromium itself and written to
	// DevToolsActivePort in this fresh profile.
	cmd := exec.Command(executable,
		"--remote-debugging-port=0",
		"--remote-allow-origins=*",
		"--user-data-dir="+profile,
		"--no-first-run",
	)
	cmd.Dir = profile
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	configureOfficialCommand(cmd)
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(profile)
		return nil, fmt.Errorf("start official client: %w", err)
	}
	bridge := &officialBridge{cmd: cmd, profile: profile, profileFallback: profileFallback}
	startCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	port, err := bridge.waitForDevToolsPort(startCtx)
	if err == nil {
		bridge.ws, err = bridge.connectRenderer(startCtx, port)
		bridge.port = port
	}
	if err != nil {
		bridge.Close()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if bridge.profileFallback {
			return nil, fmt.Errorf("official native bridge did not start: this quarkdav.exe is running from a restricted directory; copy quarkdav.exe to %%TEMP%% and run that copy: %w", err)
		}
		return nil, fmt.Errorf("official native bridge did not start: %w", err)
	}
	return bridge, nil
}

// createOfficialProfileDir prefers the OS temp directory, then the per-user
// cache/config directories. Some restricted desktop sandboxes deny a freshly
// built executable any write outside its own directory; as a last resort the
// executable directory itself is used. The profile keeps the 0700/user-profile
// ACL behavior of the standard paths and is always removed by officialBridge.Close.
func createOfficialProfileDir() (string, bool, error) {
	bases := []string{os.TempDir()}
	if dir, err := os.UserCacheDir(); err == nil && dir != "" {
		bases = append(bases, filepath.Join(dir, "quarkdav"))
	}
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		bases = append(bases, filepath.Join(dir, "quarkdav"))
	}
	fallbackIndex := -1
	if executable, err := os.Executable(); err == nil && executable != "" {
		bases = append(bases, filepath.Dir(executable))
		fallbackIndex = len(bases) - 1
	}
	profile, usedIndex, err := createOfficialProfileInBases(bases)
	if err != nil {
		return "", false, fmt.Errorf("create isolated official profile: %w", err)
	}
	return profile, fallbackIndex >= 0 && usedIndex == fallbackIndex, nil
}

// createOfficialProfileInBases is the testable directory-selection core.
func createOfficialProfileInBases(bases []string) (string, int, error) {
	var firstErr error
	for i, base := range bases {
		if err := os.MkdirAll(base, 0o700); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		dir, err := os.MkdirTemp(base, "quarkdav-official-")
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			_ = os.RemoveAll(dir)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		return dir, i, nil
	}
	if firstErr == nil {
		firstErr = errors.New("no writable profile directory")
	}
	return "", -1, firstErr
}

func (b *officialBridge) waitForDevToolsPort(ctx context.Context) (int, error) {
	path := b.profile + "/DevToolsActivePort"
	for {
		raw, err := os.ReadFile(path)
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(lines) >= 1 {
				if port, convErr := strconv.Atoi(strings.TrimSpace(lines[0])); convErr == nil && port > 0 && port <= 65535 {
					return port, nil
				}
			}
		}
		if err := sleepWithContext(ctx, 200*time.Millisecond); err != nil {
			return 0, errors.New("timed out waiting for official client debugging endpoint")
		}
	}
}

func (b *officialBridge) connectRenderer(ctx context.Context, port int) (*websocket.Conn, error) {
	client := &http.Client{Timeout: 800 * time.Millisecond}
	listURL := "http://127.0.0.1:" + strconv.Itoa(port) + "/json/list"
	origin := "http://127.0.0.1:" + strconv.Itoa(port)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err == nil {
			var targets []struct {
				Type              string `json:"type"`
				URL               string `json:"url"`
				WebSocketDebugger string `json:"webSocketDebuggerUrl"`
			}
			decodeErr := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&targets)
			_ = resp.Body.Close()
			if decodeErr == nil {
				for _, target := range targets {
					if target.Type != "page" || target.WebSocketDebugger == "" || !isOfficialCloudDriveRendererURL(target.URL) {
						continue
					}
					// The endpoint is guaranteed loopback; Origin is the same
					// ephemeral loopback origin accepted by the official app.
					ws, dialErr := websocket.Dial(target.WebSocketDebugger, "", origin)
					if dialErr == nil {
						return ws, nil
					}
				}
			}
		}
		if err := sleepWithContext(ctx, 250*time.Millisecond); err != nil {
			return nil, errors.New("timed out waiting for official renderer target")
		}
	}
}

// isOfficialCloudDriveRendererURL selects the first-party cloud drive main
// renderer only. On Windows the official client also opens Qwen voice-agent
// pages whose URL ends in "/renderer/index.html" and which expose the same
// chrome.account namespace; connecting to those makes Drive XHRs cross-origin
// and fail. The cloud drive target is under /clouddrive/renderer/index.html on
// both macOS and Windows.
func isOfficialCloudDriveRendererURL(raw string) bool {
	return strings.Contains(raw, "/clouddrive/renderer/index.html")
}

func (b *officialBridge) Close() {
	if b == nil {
		return
	}
	if b.ws != nil {
		_ = b.ws.Close()
		b.ws = nil
	}
	b.port = 0
	if b.cmd != nil && b.cmd.Process != nil {
		stopOfficialProcess(b.cmd)
		b.cmd = nil
	}
	if b.profile != "" {
		// Helpers may still be flushing their own temporary files after the
		// browser process exits. Retry briefly so credentials are not left.
		for i := 0; i < 20; i++ {
			if os.RemoveAll(b.profile) == nil {
				if _, err := os.Stat(b.profile); errors.Is(err, os.ErrNotExist) {
					break
				}
			}
			time.Sleep(150 * time.Millisecond)
		}
		b.profile = ""
	}
}
