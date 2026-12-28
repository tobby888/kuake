package quark

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultNativeAccountBase is the gateway used by chrome.account's native
	// QR methods in the official Windows 7.7.5.1119 build. Requests are POSTed
	// to /wsg_access as text/plain whose body is a WSG-encrypted form map.
	DefaultNativeAccountBase = "https://access-open.quark.cn"

	nativeAccountPath       = "/wsg_access"
	nativeAccountClientID   = "533"
	nativeAccountVersion    = "1.2"
	nativeAccountSalt       = "cti30uk26JyjgDQI"
	nativeAccountVersionStr = "7.7.5.1119"
	nativeAccountUserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36 QuarkPC/7.7.5.1119"
	nativeQRURLTemplate     = "https://su.quark.cn/8_iWD15?uc_param_str=&token=%s&tid=%s&client_id=533&uc_biz_str=S%%3Acustom%%7COPT%%3ASAREA%%400%%7COPT%%3AIMMERSIVE%%401%%7COPT%%3ABACK_BTN_STYLE%%400&platform=win"

	nativeAccountStatusSuccess int64 = 20000
	nativeAccountStatusWaiting int64 = 55401
	nativeAccountStatusExpired int64 = 55402
	nativeAccountStatusReentry int64 = -2
	nativeAccountStatusAbort   int64 = -3
)

var (
	errNativeEmptyToken        = errors.New("native login: server returned an empty QR token")
	errNativeEmptyTicket       = errors.New("native login: confirmed response did not include service_ticket")
	errNativeUnsupportedStatus = errors.New("native login: unsupported account response status")
)

type nativeAccountDevice struct {
	Machine string
	UTDID   string
	UMID    string
	Version string
}

func randomNativeID(nBytes int, alphabet string) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand failure is practically unrecoverable; use the time as a
		// last-resort non-constant identity rather than panicking.
		binary.BigEndian.PutUint64(buf, uint64(time.Now().UnixNano()))
	}
	if alphabet == "" {
		return hex.EncodeToString(buf)
	}
	out := make([]byte, nBytes)
	for i, b := range buf {
		out[i] = alphabet[int(b)%len(alphabet)]
	}
	return string(out)
}

// discoverNativeUTDID reuses the machine's registered Alibaba UTDID when the
// official desktop client has previously stored it in its own update-history
// log. The Drive file gateway's device-limit check recognises that identity;
// a random replacement is rejected with code 32009 even though account login
// and non-file APIs succeed. No client process is started or loaded. An
// explicit environment override is useful on machines without that log.
func discoverNativeUTDID() string {
	if v := strings.TrimSpace(os.Getenv("QUARKDAV_NATIVE_UTDID")); len(v) == 24 {
		return v
	}
	cache, err := os.UserCacheDir()
	if err != nil || cache == "" {
		return ""
	}
	path := filepath.Join(cache, "Quark", "User Data", "pars_data", "files", "upgrade_debug_history.jsonl")
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 8<<20 {
		return ""
	}
	var record struct {
		Request struct {
			ExtraInfo struct {
				UTDID string `json:"utdid"`
			} `json:"extraInfo"`
		} `json:"request"`
	}
	last := ""
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if json.Unmarshal(line, &record) == nil {
			if v := strings.TrimSpace(record.Request.ExtraInfo.UTDID); len(v) == 24 {
				last = v
			}
		}
	}
	return last
}

func newNativeAccountDevice() nativeAccountDevice {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "Windows-PC"
	}
	utdid := discoverNativeUTDID()
	if utdid == "" {
		utdid = "qre" + randomNativeID(21, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")
	}
	return nativeAccountDevice{
		Machine: host,
		UTDID:   utdid,
		UMID:    "qre-" + randomNativeID(32, ""),
		Version: nativeAccountVersionStr,
	}
}

// clientInfo reproduces the native BuildClientInfo value before serialization.
// Note the field order is fixed and the separators are backticks.
func (d nativeAccountDevice) clientInfo() string {
	values := [][2]string{
		{"app_name", "ucpro"},
		{"bssid", ""},
		{"client_identity", nativeAccountClientID},
		{"idfa", ""},
		{"imei", ""},
		{"imsi", ""},
		{"ip", ""},
		{"mac", ""},
		{"machine", d.Machine},
		{"net_id", ""},
		{"net_type", ""},
		{"os", "Windows"},
		{"port", "9001"},
		{"sn", ""},
		{"ssid", ""},
		{"umid", d.UMID},
		{"utdid", d.UTDID},
		{"version", d.Version},
	}
	var b strings.Builder
	for i, kv := range values {
		if i > 0 {
			b.WriteByte('`')
		}
		b.WriteString(kv[0])
		b.WriteByte(':')
		b.WriteString(kv[1])
	}
	return b.String()
}

// applyNativeRendererParams adds the dynamic/common query parameters injected
// by the Windows official renderer's request interceptor. The Drive gateway
// rejects otherwise well-formed requests as code 14007 "[parms forbid]" when
// these fields are absent (notably ut/ mt/ bi/ ch/ la/ nt/ nw/ pf).
func (c *Client) applyNativeRendererParams(q url.Values) {
	if c == nil || q == nil || !c.profile.rendererHeaders || c.profile.rendererPlatform != "windows" {
		return
	}
	params := [][2]string{
		{"bi", "999"},
		{"ch", "pcquark@sem_pinzhuanbingsempckk"},
		{"la", "zh-CN"},
		{"nt", "99"},
		{"nw", "0"},
		{"pf", "5001"},
		{"mt", c.nativeDevice.UMID},
	}
	for _, kv := range params {
		if !q.Has(kv[0]) && kv[1] != "" {
			q.Set(kv[0], kv[1])
		}
	}
	if !q.Has("ut") && c.nativeDevice.UTDID != "" {
		if ut, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte(c.nativeDevice.UTDID)); err == nil {
			q.Set("ut", ut)
		}
	}
}

// nativeDefaultNickname reproduces the fallback in
// OnGetUserBasicInfoByServiceTicketDone (0x43eba30): prefix "夸父" plus the
// last four bytes of uid_string, or the whole uid when shorter than five bytes.
func nativeDefaultNickname(uid string) string {
	if len(uid) >= 5 {
		uid = uid[len(uid)-4:]
	}
	return "夸父" + uid
}

// nativePercentEncodeValue uses the bitmap recovered from PercentEncodeValue.
// Bytes in this set stay literal; all other bytes (including space) are
// percent-encoded with uppercase hex. Native calls this with use_plus=0.
const nativeRawSafe = "!()*,-./0123456789:ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijklmnopqrstuvwxyz~"

func nativePercentEncodeValue(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if strings.IndexByte(nativeRawSafe, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hexDigits[c>>4])
		b.WriteByte(hexDigits[c&0x0f])
	}
	return b.String()
}

// nativeSerializeFields joins sorted key=value pairs after percent-encoding
// values. The signature itself is computed over the unescaped values.
func nativeSerializeFields(fields map[string]string) string {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(nativePercentEncodeValue(fields[k]))
	}
	return b.String()
}

// nativeSignPreimage concatenates sorted key=value pairs with no separator,
// then appends the fixed account salt. This ordering was verified against
// captured official requests for both token acquisition and polling.
func nativeSignPreimage(fields map[string]string) string {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		if k == "sign" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(fields[k])
	}
	b.WriteString(nativeAccountSalt)
	return b.String()
}

func nativeBuildAccountPayloadFields(method, clientInfo, requestID string, extra map[string]string) (string, map[string]string, error) {
	if requestID == "" {
		return "", nil, errors.New("native login: empty request id")
	}
	fields := map[string]string{
		"client_id":   nativeAccountClientID,
		"client_info": clientInfo,
		"method":      method,
		"request_id":  requestID,
		"v":           nativeAccountVersion,
	}
	for k, v := range extra {
		if k != "" && v != "" && k != "sign" {
			fields[k] = v
		}
	}
	sig, err := nativeWSGSign(nativeWSGNumber, []byte(nativeSignPreimage(fields)))
	if err != nil {
		return "", nil, err
	}
	fields["sign"] = sig
	payload, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte(nativeSerializeFields(fields)))
	if err != nil {
		return "", nil, err
	}
	return payload, fields, nil
}

func nativeBuildAccountPayload(method, clientInfo, token, requestID string) (string, map[string]string, error) {
	extra := map[string]string{}
	if token != "" {
		extra["token"] = token
	}
	return nativeBuildAccountPayloadFields(method, clientInfo, requestID, extra)
}

type nativeAccountResponse struct {
	Status  int64           `json:"status"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (c *Client) nativeAccountEndpoint() string {
	base := c.opts.NativeAccountBaseURL
	if base == "" {
		base = DefaultNativeAccountBase
	}
	return strings.TrimRight(base, "/") + nativeAccountPath
}

func (c *Client) nativeAccountHTTPClient() *http.Client {
	base := c.opts.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	return &http.Client{
		Transport: base,
		Timeout:   30 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// postNativeAccount sends an encrypted account map to /wsg_access and decrypts
// the encrypted JSON response. No installed desktop binary is involved.
func (c *Client) postNativeAccount(ctx context.Context, payload string) (nativeAccountResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.nativeAccountEndpoint(), strings.NewReader(payload))
	if err != nil {
		return nativeAccountResponse{}, err
	}
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("User-Agent", nativeAccountUserAgent)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	resp, err := c.nativeAccountHTTPClient().Do(req)
	if err != nil {
		return nativeAccountResponse{}, stripURLFromTransportError(err)
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxLoginBody))
	_ = resp.Body.Close()
	if readErr != nil {
		return nativeAccountResponse{}, fmt.Errorf("native account response read: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nativeAccountResponse{}, fmt.Errorf("native account endpoint returned HTTP %d", resp.StatusCode)
	}
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return nativeAccountResponse{}, errors.New("native account endpoint returned an empty response")
	}
	number, plain, err := nativeWSGDecryptBase64(string(body))
	if err != nil {
		return nativeAccountResponse{}, err
	}
	if number != nativeWSGNumber {
		return nativeAccountResponse{}, fmt.Errorf("native account response used unexpected WSG key %#x", number)
	}
	var out nativeAccountResponse
	if err := json.Unmarshal(plain, &out); err != nil {
		return nativeAccountResponse{}, fmt.Errorf("native account response JSON: %w", err)
	}
	return out, nil
}

// nativeTicketFromData accepts the direct service-ticket shape and the nested
// shapes used by older/newer account managers.
func nativeTicketFromData(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var direct string
	if json.Unmarshal(raw, &direct) == nil && strings.TrimSpace(direct) != "" {
		return strings.TrimSpace(direct)
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return ""
	}
	for _, key := range []string{"service_ticket", "serviceTicket", "st"} {
		if v, ok := obj[key]; ok {
			if s, ok := rawJSONScalar(v); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	if nested, ok := obj["data"]; ok {
		if ticket := nativeTicketFromData(nested); ticket != "" {
			return ticket
		}
	}
	return ""
}

func nativeDataString(raw json.RawMessage, keys ...string) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return ""
	}
	for _, key := range keys {
		if v, ok := obj[key]; ok {
			if s, ok := rawJSONScalar(v); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	if nested, ok := obj["data"]; ok {
		return nativeDataString(nested, keys...)
	}
	return ""
}

func nativeTraceID() string {
	return randomNativeID(16, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")
}

// StartNativeQRLogin acquires a QR token using the recovered native WSG
// account protocol, without launching or loading the official desktop client.
func (c *Client) StartNativeQRLogin(ctx context.Context) (*QRLogin, error) {
	requestID, err := newUUIDv4()
	if err != nil {
		return nil, &LoginError{Stage: LoginStageToken, Err: fmt.Errorf("generate login request id: %w", err)}
	}
	payload, fields, err := nativeBuildAccountPayload("cas.getTokenForQrcodeLogin", c.nativeDevice.clientInfo(), "", requestID)
	if err != nil {
		return nil, &LoginError{Stage: LoginStageToken, Err: err}
	}
	resp, err := c.postNativeAccount(ctx, payload)
	if err != nil {
		return nil, &LoginError{Stage: LoginStageToken, Err: err}
	}
	if resp.Status != nativeAccountStatusSuccess {
		return nil, &LoginError{Stage: LoginStageToken, Status: resp.Status, Message: trimForError(resp.Message, 200)}
	}
	var data struct {
		Token   string `json:"token"`
		TraceID string `json:"__trace_id__"`
	}
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &data); err != nil {
			return nil, &LoginError{Stage: LoginStageToken, Err: fmt.Errorf("decode native token data: %w", err)}
		}
	}
	token := strings.TrimSpace(data.Token)
	if token == "" {
		return nil, &LoginError{Stage: LoginStageToken, Err: errNativeEmptyToken}
	}
	traceID := strings.TrimSpace(data.TraceID)
	if traceID == "" {
		traceID = nativeTraceID()
	}
	qrURL := fmt.Sprintf(nativeQRURLTemplate, token, traceID)
	return &QRLogin{URL: qrURL, requestID: fields["request_id"], token: token, traceID: traceID, native: true}, nil
}

// PollNativeQRLogin performs one native WSG poll for the QR token. Server
// status 55401 means waiting, 55402 means expired, 20000 means confirmed and
// data.service_ticket is then available for the subsequent ticket exchange.
func (c *Client) PollNativeQRLogin(ctx context.Context, qr *QRLogin) (*QRPoll, error) {
	if qr == nil || qr.token == "" || !qr.native {
		return nil, errors.New("invalid native QR login session")
	}
	requestID, err := newUUIDv4()
	if err != nil {
		return nil, &LoginError{Stage: LoginStagePoll, Err: fmt.Errorf("generate poll request id: %w", err)}
	}
	payload, _, err := nativeBuildAccountPayload("cas.getServiceTicketByQrcodeToken", c.nativeDevice.clientInfo(), qr.token, requestID)
	if err != nil {
		return nil, &LoginError{Stage: LoginStagePoll, Err: err}
	}
	resp, err := c.postNativeAccount(ctx, payload)
	if err != nil {
		return nil, &LoginError{Stage: LoginStagePoll, Err: err}
	}
	msg := trimForError(resp.Message, 200)
	switch resp.Status {
	case nativeAccountStatusSuccess:
		ticket := nativeTicketFromData(resp.Data)
		if ticket == "" {
			return nil, &LoginError{Stage: LoginStagePoll, Status: resp.Status, Err: errNativeEmptyTicket}
		}
		if msg == "" {
			msg = "confirmed"
		}
		uid := nativeDataString(resp.Data, "uid_string", "uidString", "uid")
		return &QRPoll{Status: QRConfirmed, Message: msg, ticket: ticket, uidString: uid}, nil
	case nativeAccountStatusWaiting, nativeAccountStatusReentry, nativeAccountStatusAbort:
		if msg == "" {
			msg = "waiting for scan"
		}
		return &QRPoll{Status: QRWaiting, Message: msg}, nil
	case nativeAccountStatusExpired:
		if msg == "" {
			msg = "QR code expired"
		}
		return &QRPoll{Status: QRExpired, Message: msg, statusCode: resp.Status}, nil
	default:
		if msg == "" {
			msg = fmt.Sprintf("status=%d", resp.Status)
		}
		return &QRPoll{Status: QRFailed, Message: msg, statusCode: resp.Status}, nil
	}
}

// nativeAccountCall signs, encrypts and POSTs one method through the native
// /wsg_access protocol. extra entries become ordinary signed form fields.
func (c *Client) nativeAccountCall(ctx context.Context, method string, extra map[string]string) (nativeAccountResponse, error) {
	requestID, err := newUUIDv4()
	if err != nil {
		return nativeAccountResponse{}, err
	}
	payload, _, err := nativeBuildAccountPayloadFields(method, c.nativeDevice.clientInfo(), requestID, extra)
	if err != nil {
		return nativeAccountResponse{}, err
	}
	return c.postNativeAccount(ctx, payload)
}

type nativeDerivedCredentials struct {
	UID       string
	Ticket    string
	Nickname  string
	VCode     string
	UIDWSG    string
	KPS       string
	Sign      string
	UTDID     string
	KUUS      string
	UUS       string
	KUSPlain  string
	SignInput string
}

// deriveNativeCredentials reproduces the post-login material that the official
// AccountManager and KuusManager place into chrome.account.getUserInfo and the
// two modern cookies. vcode is the caller-supplied millisecond timestamp.
func deriveNativeCredentials(device nativeAccountDevice, uid, ticket, nickname, memberType, vcode string, now time.Time) (nativeDerivedCredentials, error) {
	if strings.TrimSpace(uid) == "" || strings.TrimSpace(ticket) == "" {
		return nativeDerivedCredentials{}, errors.New("native account: uid and service_ticket are required")
	}
	if vcode == "" {
		vcode = strconv.FormatInt(now.UnixMilli(), 10)
	}
	enc := func(plain string) (string, error) {
		return nativeWSGEncryptBase64(nativeWSGNumber, []byte(plain))
	}
	uidWsg, err := enc(uid)
	if err != nil {
		return nativeDerivedCredentials{}, err
	}
	kps, err := enc("token=" + ticket + "&uid=" + uid + "&nickname=" + nickname)
	if err != nil {
		return nativeDerivedCredentials{}, err
	}
	last := ""
	if vcode != "" {
		last = vcode[len(vcode)-1:]
	}
	signPreimage := vcode[:min(5, len(vcode))] + ticket + uid + nickname + last
	md5sum := md5.Sum([]byte(signPreimage))
	signMD5 := hex.EncodeToString(md5sum[:])
	sign, err := enc(signMD5)
	if err != nil {
		return nativeDerivedCredentials{}, err
	}
	utdid, err := enc(device.UTDID)
	if err != nil {
		return nativeDerivedCredentials{}, err
	}
	kuus, err := enc(fmt.Sprintf("ucid=%s&st=%s&time=%d", uid, ticket, now.Unix()))
	if err != nil {
		return nativeDerivedCredentials{}, err
	}
	// AccountApi::GetUusRequest builds this exact plaintext and encrypts it with
	// WSG number 0x3714. `sv` and `ve` are initialized by the native config
	// constructor to the build's version and release channel.
	uusPlain := fmt.Sprintf("ucid=%s&time=%d&cdmt=%s&ve=%s&sv=release", uid, now.UnixMilli(), memberType, nativeAccountVersionStr)
	uus, err := enc(uusPlain)
	if err != nil {
		return nativeDerivedCredentials{}, err
	}
	return nativeDerivedCredentials{
		UID: uid, Ticket: ticket, Nickname: nickname, VCode: vcode,
		UIDWSG: uidWsg, KPS: kps, Sign: sign, UTDID: utdid,
		KUUS: kuus, UUS: uus, KUSPlain: uusPlain, SignInput: signPreimage,
	}, nil
}

// The official main process refreshes KUUS and UUS in loopCheckUUS() every
// 30 seconds. KuusManager additionally guards its cached value with a 60
// second getter, but the 30-second loop is what determines how stale a cookie
// may be when the renderer sends it. Since this package has no Electron main
// loop, each request acts as that refresh tick: values older than one official
// loop interval are regenerated before use. This gives the same freshness
// guarantee as the official client without a timer that would keep rewriting
// the session file while the client is idle.
const nativeCookieLoopInterval = 30 * time.Second

type nativeCookieIdentity struct {
	UID           string
	ServiceTicket string
	MemberType    string
}

// nativeCookieState copies the official client's in-memory model. KuusManager
// and the UUS updater never decrypt the cookie they last issued; they compare
// against an in-memory update clock and immediately regenerate after a ticket,
// account, or member-type change. Wall-clock UnixNano is stored explicitly so
// a laptop suspend/resume cannot leave a cookie looking fresh to a monotonic
// clock while its server-visible timestamp is already stale.
type nativeCookieState struct {
	mu          sync.Mutex
	identity    nativeCookieIdentity
	initialized bool
	kuus        string
	uus         string
	kuusAt      int64
	uusAt       int64
}

func nativeCookieDue(last int64, now time.Time, interval time.Duration) bool {
	if last == 0 {
		return true
	}
	elapsed := now.UnixNano() - last
	// A backward wall-clock adjustment must not postpone refresh forever.
	return elapsed < 0 || time.Duration(elapsed) >= interval
}

// recoverNativeAuthSecrets fills uid / service_ticket / member_type from
// material already present on disk: kps_wg is WSG(base64) of
// "token=<ticket>&uid=<uid>&nickname=<name>" and __uus carries cdmt=<member>.
// Official-desktop-exported sessions only store the opaque headers, so this
// lets the client refresh the short-lived __kuus cookie without re-login.
func (c *Client) recoverNativeAuthSecrets() {
	if c == nil || !c.nativeAuth.Complete() {
		return
	}
	// kps_wg and __uus are the authoritative material issued at login. Always
	// refresh the convenience fields from them when they decrypt: a session
	// that survived a re-login or header capture may still carry stale plain
	// uid/ticket/member values from the previous identity.
	if num, plain, err := nativeWSGDecryptBase64(c.nativeAuth.KPS); err == nil && num == nativeWSGNumber {
		uid, ticket := parseNativeKPS(string(plain))
		if uid != "" {
			c.nativeAuth.UID = uid
		}
		if ticket != "" {
			c.nativeAuth.ServiceTicket = ticket
		}
	}
	if c.store != nil {
		// Membership can legitimately be absent for a basic account, but a
		// decodable cookie still carries the authoritative value.
		if uus := c.store.Get("__uus"); uus != "" {
			if num, plain, err := nativeWSGDecryptBase64(uus); err == nil && num == nativeWSGNumber {
				text := string(plain)
				member := nativeFieldValue(text, "cdmt")
				ucid := nativeFieldValue(text, "ucid")
				if member != "" && (c.nativeAuth.UID == "" || ucid == c.nativeAuth.UID) {
					c.nativeAuth.MemberType = member
				}
			}
		}
	}
}

// parseNativeKPS extracts token and uid from the decrypted kps_wg header.
func parseNativeKPS(plain string) (uid, ticket string) {
	for _, field := range strings.Split(plain, "&") {
		key, value, ok := strings.Cut(field, "=")
		if !ok {
			continue
		}
		switch key {
		case "uid":
			uid = value
		case "token":
			ticket = value
		}
	}
	return uid, ticket
}

// nativeFieldValue returns a top-level form field from a decrypted WSG
// payload, without decoding nested values.
func nativeFieldValue(plain, name string) string {
	for _, field := range strings.Split(plain, "&") {
		key, value, ok := strings.Cut(field, "=")
		if ok && key == name {
			return value
		}
	}
	return ""
}

// refreshNativeCookies renews __kuus/__uus like the official main process's
// loopCheckUUS(), KuusManager.update() and syncCloudDriveAuthCookies(). A fresh
// client refreshes immediately (the official cold-start queryAll does the
// same), a 30-second interval prevents needless persistence writes, and an
// account/ticket/member-type change rotates the cookies immediately.
//
// The state lock covers the complete compare-generate-write cycle. Previously
// several prebuffer workers could all observe a stale cookie and rotate it
// independently, sending different __kuus values on concurrently opened CDN
// ranges. Serializing this cycle mirrors the single-threaded Electron main
// process and removes that intermittent auth-expired failure mode.
func (c *Client) refreshNativeCookies(now time.Time) {
	c.refreshNativeCookiesMode(now, false)
}

// forceRefreshNativeCookies retries a request whose server rejected the
// current native cookie even though the local 30-second clock had not elapsed.
func (c *Client) forceRefreshNativeCookies(now time.Time) {
	c.refreshNativeCookiesMode(now, true)
}

func (c *Client) refreshNativeCookiesMode(now time.Time, force bool) {
	if c == nil || c.store == nil || c.nativeAuth.UID == "" || c.nativeAuth.ServiceTicket == "" {
		return
	}
	identity := nativeCookieIdentity{
		UID:           c.nativeAuth.UID,
		ServiceTicket: c.nativeAuth.ServiceTicket,
		MemberType:    c.nativeAuth.MemberType,
	}
	c.nativeCookies.mu.Lock()
	defer c.nativeCookies.mu.Unlock()
	state := &c.nativeCookies
	if !state.initialized || state.identity != identity {
		state.identity = identity
		state.initialized = true
		state.kuusAt = 0
		state.uusAt = 0
	}
	if force {
		state.kuusAt = 0
		state.uusAt = 0
	}

	updates := make([]string, 0, 2)
	if state.kuus == "" || nativeCookieDue(state.kuusAt, now, nativeCookieLoopInterval) {
		plain := fmt.Sprintf("ucid=%s&st=%s&time=%d", identity.UID, identity.ServiceTicket, now.Unix())
		if kuus, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte(plain)); err == nil {
			if kuus != state.kuus {
				state.kuus = kuus
				state.kuusAt = now.UnixNano()
			}
		}
	}
	if state.kuus != "" && c.store.Get("__kuus") != state.kuus {
		updates = append(updates, "__kuus="+state.kuus)
	}

	if identity.MemberType != "" && (state.uus == "" || nativeCookieDue(state.uusAt, now, nativeCookieLoopInterval)) {
		plain := fmt.Sprintf("ucid=%s&time=%d&cdmt=%s&ve=%s&sv=release",
			identity.UID, now.UnixMilli(), identity.MemberType, nativeAccountVersionStr)
		if uus, err := nativeWSGEncryptBase64(nativeWSGNumber, []byte(plain)); err == nil {
			if uus != state.uus {
				state.uus = uus
				state.uusAt = now.UnixNano()
			}
		}
	}
	if state.uus != "" && c.store.Get("__uus") != state.uus {
		updates = append(updates, "__uus="+state.uus)
	}
	if len(updates) > 0 {
		c.store.MergeHeader(strings.Join(updates, "; "))
	}
}

// seedNativeCookies records cookies generated while completing login. The
// official queryAll installs getUus() and KuusManager's value together; doing
// the same avoids an extra rotation on the first request after login.
func (c *Client) seedNativeCookies(now time.Time, kuus, uus string) {
	if c == nil {
		return
	}
	// Keep the locked mutex in place while replacing the login values.
	state := &c.nativeCookies
	state.mu.Lock()
	defer state.mu.Unlock()
	state.identity = nativeCookieIdentity{
		UID:           c.nativeAuth.UID,
		ServiceTicket: c.nativeAuth.ServiceTicket,
		MemberType:    c.nativeAuth.MemberType,
	}
	state.initialized = true
	state.kuus, state.uus = kuus, uus
	state.kuusAt = now.UnixNano()
	state.uusAt = 0
	if uus != "" {
		state.uusAt = now.UnixNano()
	}
}

func (c *Client) nativeMemberType(ctx context.Context) (string, error) {
	q := url.Values{
		"fetch_subscribe":  {"true"},
		"fetch_identity":   {"true"},
		"_ch":              {"home"},
		"fetch_has_shared": {"true"},
	}
	env, err := c.doJSON(ctx, http.MethodGet, "/1/clouddrive/member", q, nil)
	if err != nil {
		return "", err
	}
	memberType := nativeDataString(env.Data, "member_type", "memberType")
	if memberType == "" {
		return "", errors.New("native account: /1/clouddrive/member response has no member_type")
	}
	return memberType, nil
}

// ValidateNativeSession checks an independently established session against
// the authenticated member endpoint. It is used by diagnostics instead of the
// stricter file-listing probe, which has an additional gateway parameter/TLS
// guard (HTTP 403 code 14007) even when the account session is valid.
func (c *Client) ValidateNativeSession(ctx context.Context) error {
	if c == nil || !c.nativeAuth.Complete() {
		return errors.New("native session: missing X-U authentication material")
	}
	memberType, err := c.nativeMemberType(ctx)
	if err != nil {
		return err
	}
	if memberType == "" {
		return errors.New("native session: member endpoint returned no member_type")
	}
	return nil
}

// finishNativeLogin performs the two post-scan account calls observed in the
// official AccountManager, derives the renderer security material locally and
// populates the modern __kuus/__uus cookies plus X-U-* NativeAuth headers.
func (c *Client) finishNativeLogin(ctx context.Context, ticket, uidHint string) (AccountInfo, error) {
	basic, err := c.nativeAccountCall(ctx, "cas.getUserBasicInfoByServiceTicket", map[string]string{"service_ticket": ticket})
	if err != nil {
		return AccountInfo{}, &LoginError{Stage: LoginStageExchange, Err: fmt.Errorf("native GetUserBasicInfo: %w", err)}
	}
	if basic.Status != nativeAccountStatusSuccess && basic.Status != 20002 {
		return AccountInfo{}, &LoginError{Stage: LoginStageExchange, Status: basic.Status, Message: trimForError(basic.Message, 200)}
	}
	uid := nativeDataString(basic.Data, "uid_string", "uidString", "uid")
	if uid == "" {
		uid = uidHint
	}
	nickname := nativeDataString(basic.Data, "nickname", "nick_name")
	avatarURL := nativeDataString(basic.Data, "avatar_uri", "avatar_url", "avatarUri", "avatarUrl")
	if newTicket := nativeTicketFromData(basic.Data); newTicket != "" {
		ticket = newTicket
	}
	if uid == "" || ticket == "" {
		return AccountInfo{}, &LoginError{Stage: LoginStageExchange, Err: errors.New("native GetUserBasicInfo response is missing uid_string or service_ticket")}
	}
	if nickname == "" {
		// The native manager computes and stores this fallback before building
		// kps_wg; both kps_wg and later sign_wg therefore cover this nickname.
		nickname = nativeDefaultNickname(uid)
	}

	// The native manager launches this profile fetch after basic info. It
	// supplies optional display fields and is not needed for security material.
	if profile, profileErr := c.nativeAccountCall(ctx, "account.getProfileByServiceTicket", map[string]string{"service_ticket": ticket}); profileErr == nil && profile.Status == nativeAccountStatusSuccess {
		if avatarURL == "" {
			avatarURL = nativeDataString(profile.Data, "original_avatar_uri", "avatar_url")
		}
	}

	vcode := strconv.FormatInt(time.Now().UnixMilli(), 10)
	now := time.Now()
	// Fetch member_type after installing provisional kuus/auth headers. At this
	// point uus is not yet known; the native main process likewise sends its
	// first member request after generating kuus and before getUus completes.
	preliminary, err := deriveNativeCredentials(c.nativeDevice, uid, ticket, nickname, "placeholder", vcode, now)
	if err != nil {
		return AccountInfo{}, &LoginError{Stage: LoginStageExchange, Err: err}
	}
	c.nativeAuth = NativeAuth{
		KPS: preliminary.KPS, Sign: preliminary.Sign, VCode: preliminary.VCode,
		UTDID: c.nativeDevice.UTDID, UMID: c.nativeDevice.UMID, Machine: c.nativeDevice.Machine,
		UID: uid, ServiceTicket: ticket,
		Independent: true,
	}
	c.store.MergeHeader("__kuus=" + preliminary.KUUS)
	c.seedNativeCookies(now, preliminary.KUUS, "")
	memberType, err := c.nativeMemberType(ctx)
	if err != nil {
		return AccountInfo{}, &LoginError{Stage: LoginStageExchange, Err: fmt.Errorf("native member_type: %w", err)}
	}
	// The member lookup can take seconds. Build the final cookies at the same
	// point in the sequence as the official client's queryAll: after member
	// info and getUus have returned, not with the timestamp captured before
	// that network call.
	now = time.Now()
	creds, err := deriveNativeCredentials(c.nativeDevice, uid, ticket, nickname, memberType, vcode, now)
	if err != nil {
		return AccountInfo{}, &LoginError{Stage: LoginStageExchange, Err: err}
	}
	c.nativeAuth = NativeAuth{
		KPS: creds.KPS, Sign: creds.Sign, VCode: creds.VCode,
		UTDID: c.nativeDevice.UTDID, UMID: c.nativeDevice.UMID, Machine: c.nativeDevice.Machine,
		UID: uid, ServiceTicket: ticket, MemberType: memberType,
		Independent: true,
	}
	c.store.MergeHeader("__kuus=" + creds.KUUS + "; __uus=" + creds.UUS)
	c.seedNativeCookies(now, creds.KUUS, creds.UUS)
	auth := c.nativeAuth
	return AccountInfo{Nickname: nickname, UserID: uid, AvatarURL: avatarURL, NativeAuth: &auth}, nil
}

// LoginWithNativeQR drives the complete QR lifecycle with no official client
// process or binary. After confirmation the service ticket is handed to the
// existing first-party ticket exchange and session validation path.
func (c *Client) LoginWithNativeQR(ctx context.Context, hooks LoginHooks) (AccountInfo, error) {
	// Pure native mode must never lazily start the installed client from the
	// API transport after login. Direct first-party TLS fallback remains.
	c.disableOfficialBridgeFactory()
	if hooks.PollInterval <= 0 {
		hooks.PollInterval = time.Second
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
		qr, err := c.StartNativeQRLogin(ctx)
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
			poll, err := c.PollNativeQRLogin(ctx, qr)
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
				if poll.Status == QRWaiting {
					emitStatus(QRWaiting, "请使用夸克 App 扫描二维码")
				}
			}
			switch poll.Status {
			case QRWaiting, QRScanned:
				if err := sleepWithContext(ctx, hooks.PollInterval); err != nil {
					return AccountInfo{}, err
				}
			case QRConfirmed:
				emitStatus(QRConfirmed, "已确认，正在换取登录会话")
				account, err := c.finishNativeLogin(ctx, poll.ticket, poll.uidString)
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
