//go:build darwin || windows

package quark

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestOfficialQRURLMatchesRendererTemplate(t *testing.T) {
	got, err := officialQRURL("test-token", "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://su.quark.cn/1_uNQL3?uc_param_str=&token=test-token&tid=0123456789abcdef&client_id=640&uc_biz_str=S%3Acustom%7COPT%3ASAREA%400%7COPT%3AIMMERSIVE%401%7COPT%3ABACK_BTN_STYLE%400&platform=mac"
	if got != want {
		t.Fatalf("URL = %q, want %q", got, want)
	}
	if _, err := officialQRURL("", "trace"); err == nil {
		t.Fatal("missing token accepted")
	}
}

func TestOfficialWindowsQRURLMatchesRendererTemplate(t *testing.T) {
	p := newDesktopProfile(PlatformWindowsDesktop)
	got, err := officialQRURLFor(p, "test-token", "0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	want := "https://su.quark.cn/8_iWD15?uc_param_str=&token=test-token&tid=0123456789abcdef&client_id=533&uc_biz_str=S%3Acustom%7COPT%3ASAREA%400%7COPT%3AIMMERSIVE%401%7COPT%3ABACK_BTN_STYLE%400&platform=win"
	if got != want {
		t.Fatalf("Windows official URL = %q, want %q", got, want)
	}
	if _, err := officialQRURLFor(desktopProfile{}, "test-token", "trace"); err == nil {
		t.Fatal("unknown QR profile accepted")
	}
}

func TestOfficialRendererTargetSelectionExcludesChildVoicePages(t *testing.T) {
	good := []string{
		"uccd://cloud.quark/clouddrive/renderer/index.html?name=main",
		"uccd://cloud.quark/clouddrive/renderer/index.html?name=main#/list/all",
	}
	for _, raw := range good {
		if !isOfficialCloudDriveRendererURL(raw) {
			t.Errorf("cloud drive renderer %q was not selected", raw)
		}
	}
	bad := []string{
		"uccd://qwen.voice-agent/qwen-voice-agent/dist/renderer/index.html?surface=conversation",
		"uccd://qwen.voice-agent/qwen-voice-agent/dist/renderer/index.html?surface=orb",
		"chrome://new-tab-page/",
		"",
	}
	for _, raw := range bad {
		if isOfficialCloudDriveRendererURL(raw) {
			t.Errorf("non-drive target %q was selected as the API renderer", raw)
		}
	}
}

func TestOfficialProfileDirectoryFallsBackToWritableBase(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	unwritable := filepath.Join(blocker, "child")
	writable := t.TempDir()
	dir, usedIndex, err := createOfficialProfileInBases([]string{unwritable, writable})
	if err != nil {
		t.Fatalf("fallback profile directory: %v", err)
	}
	if usedIndex != 1 {
		t.Fatalf("used base index = %d, want 1", usedIndex)
	}
	defer os.RemoveAll(dir)
	if filepath.Dir(dir) != writable {
		t.Fatalf("fallback dir = %q, want under %q", dir, writable)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		t.Fatalf("profile dir stat = %v, %v", info, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatalf("profile mode = %o, want 700", info.Mode().Perm())
	}
	if _, _, err := createOfficialProfileInBases([]string{unwritable}); err == nil {
		t.Fatal("no writable profile base unexpectedly succeeded")
	}
}

func liveOfficialProfile() desktopProfile {
	if runtime.GOOS == "windows" {
		return newDesktopProfile(PlatformWindowsDesktop)
	}
	return newDesktopProfile(PlatformDarwin)
}

func TestClassifyNativePoll(t *testing.T) {
	cases := []struct {
		code int
		want QRStatus
	}{
		{0, QRConfirmed}, {20000, QRConfirmed}, {qrStatusSuccess, QRConfirmed},
		{qrStatusWaiting, QRWaiting}, {55401, QRWaiting},
		{qrStatusExpired, QRExpired}, {55402, QRExpired},
		{qrStatusScanned, QRScanned}, {qrStatusCancel, QRCanceled},
		{55403, QRFailed}, {55404, QRFailed}, {55499, QRFailed},
	}
	for _, tc := range cases {
		var p officialPollEnvelope
		p.Code = tc.code
		if got, _ := classifyNativePoll(p); got != tc.want {
			t.Errorf("code %d classified %s, want %s", tc.code, got, tc.want)
		}
	}
}

func TestNativeCookieExportKeepsOnlyUsableQuarkSession(t *testing.T) {
	guest := []nativeCookie{
		{Name: "ctoken", Value: "guest", Domain: "pan.quark.cn"},
		{Name: "__kuus", Value: "native-only", Domain: ".quark.cn"},
		{Name: "__uus", Value: "native-only", Domain: ".quark.cn"},
		{Name: "other", Value: "no", Domain: "example.com"},
	}
	if legacyNativeSessionIssued(guest) || modernNativeSessionIssued(guest, guest) {
		t.Fatal("guest ctoken classified as login")
	}
	if _, ok := nativeCookieHeader(guest, false); ok {
		t.Fatal("guest profile exported as legacy session")
	}
	// nativeCookieHeader only selects values. The freshness check against
	// guestCookies above is the authorization boundary for the modern pair.
	refreshed := []nativeCookie{
		{Name: "_UP_RI_", Value: "guest", Domain: "access-open.quark.cn", Path: "/"},
		{Name: "ctoken", Value: "guest", Domain: "pan.quark.cn", Path: "/"},
		{Name: "__kuus", Value: "issued-kuus", Domain: ".quark.cn", Path: "/"},
		{Name: "__uus", Value: "issued-uus", Domain: ".quark.cn", Path: "/"},
	}
	if !modernNativeSessionIssued(refreshed, guest) || !nativeSessionReady(refreshed, guest) {
		t.Fatal("renderer-refreshed native __kuus/__uus not recognized")
	}
	header, ok := nativeCookieHeader(refreshed, true)
	if !ok || !strings.Contains(header, "__kuus=issued-kuus") || !strings.Contains(header, "__uus=issued-uus") {
		t.Fatalf("native session cookies missing: %q", header)
	}
	if strings.Contains(header, "example.com") || strings.Contains(header, "__puus") || strings.Contains(header, "ctoken") || strings.Contains(header, "_UP_RI_") {
		t.Fatalf("native export included a cookie that Chromium would not send to drive-pc.quark.cn: %q", header)
	}
	if header != "__kuus=issued-kuus; __uus=issued-uus" {
		t.Fatalf("modern Drive cookie header = %q, want only domain/path-matched __kuus and __uus", header)
	}
	// Guest cookies already have both names. Only the refreshed pair is valid.
	halfRefreshed := []nativeCookie{
		{Name: "__kuus", Value: "issued-kuus", Domain: ".quark.cn"},
		{Name: "__uus", Value: "native-only", Domain: ".quark.cn"},
	}
	if modernNativeSessionIssued(halfRefreshed, guest) {
		t.Fatal("only one refreshed native cookie accepted")
	}

	legacy := append(append([]nativeCookie{}, guest...),
		nativeCookie{Name: "__puus", Value: "session-value", Domain: ".quark.cn"},
		nativeCookie{Name: "__pus", Value: "pus-value", Domain: "pan.quark.cn"},
		nativeCookie{Name: "bad", Value: "x\r\ny", Domain: ".quark.cn"},
	)
	if !legacyNativeSessionIssued(legacy) {
		t.Fatal("legacy native login cookie not recognized")
	}
	header, ok = nativeCookieHeader(legacy, false)
	if !ok || !strings.Contains(header, "__puus=session-value") || !strings.Contains(header, "__pus=pus-value") {
		t.Fatalf("legacy session cookies missing: %q", header)
	}
	for _, unwanted := range []string{"__kuus", "__uus", "example.com", "bad="} {
		if strings.Contains(header, unwanted) {
			t.Fatalf("legacy export included %q: %q", unwanted, header)
		}
	}
}

func TestModernNativeCookiesAndHeadersMustPassDriveValidation(t *testing.T) {
	sortCalls, profileCalls := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		cookie := r.Header.Get("Cookie")
		if !strings.Contains(cookie, "__kuus=issued-kuus") || !strings.Contains(cookie, "__uus=issued-uus") {
			t.Errorf("Drive validation did not receive refreshed native cookies")
		}
		if strings.Contains(cookie, "__puus=") || strings.Contains(cookie, "__pus=") {
			t.Errorf("modern native validation sent legacy auth cookies")
		}
		if got := r.Header.Get("X-U-KPS-WG"); got != "native-kps" {
			t.Errorf("X-U-KPS-WG = %q", got)
		}
		if got := r.Header.Get("X-U-SIGN-WG"); got != "native-sign" {
			t.Errorf("X-U-SIGN-WG = %q", got)
		}
		if got := r.Header.Get("X-U-VCODE"); got != "native-vcode" {
			t.Errorf("X-U-VCODE = %q", got)
		}
		if got := r.Header.Get("guid"); got != "" {
			t.Errorf("renderer-style Drive request unexpectedly sent main-process-only guid header")
		}
		if got := r.Header.Get("User-Agent"); got != DefaultMacUserAgent || strings.Contains(got, "Channel/") {
			t.Errorf("Mac API User-Agent = %q, want captured renderer UA without Channel", got)
		}
		for key, want := range map[string]string{
			"Accept-Language":    "zh-CN,zh;q=0.9",
			"Sec-Ch-Ua":          `"Not?A_Brand";v="99", "Chromium";v="130"`,
			"Sec-Ch-Ua-Mobile":   "?0",
			"Sec-Ch-Ua-Platform": `"macOS"`,
			"Sec-Fetch-Site":     "same-site",
			"Sec-Fetch-Mode":     "cors",
			"Sec-Fetch-Dest":     "empty",
			"Accept-Encoding":    macAcceptEncoding,
			"Priority":           macPriority,
		} {
			if got := r.Header.Get(key); got != want {
				t.Errorf("Mac renderer header %s = %q, want %q", key, got, want)
			}
		}
		for _, forbidden := range []string{"Origin", "Referer"} {
			if got := r.Header.Get(forbidden); got != "" {
				t.Errorf("Mac renderer request unexpectedly sent %s=%q", forbidden, got)
			}
		}
		if cookie != "__kuus=issued-kuus; __uus=issued-uus" {
			t.Errorf("Drive Cookie header = %q, want only domain/path-matched native cookies", cookie)
		}
		switch r.URL.Path {
		case "/1/clouddrive/file/sort":
			sortCalls++
			if strings.Contains(r.URL.RawQuery, "%3A") || strings.Contains(r.URL.RawQuery, "%2C") {
				t.Errorf("Mac query values are still Go percent-encoded: %s", r.URL.RawQuery)
			}
			if !strings.Contains(r.URL.RawQuery, "_sort=file_type:asc,updated_at:desc") {
				t.Errorf("Mac query lost raw axios sort encoding: %s", r.URL.RawQuery)
			}
			query := r.URL.Query()
			for key, want := range map[string]string{
				"pdir_fid": "0", "_page": "1", "_size": "100", "_fetch_total": "1", "_fetch_sub_dirs": "0",
				"cat": "", "kkkk": "1", "fetch_all_file": "1", "fetch_risk_file_name": "1", "last_view_file_size": "1",
				"pr": "qk_clouddrive", "fr": "mac", "sys": "darwin", "ve": "7.7.5.841",
			} {
				if got := query.Get(key); got != want {
					t.Errorf("official sort query %s = %q, want %q", key, got, want)
				}
			}
			if !query.Has("_sort") || !query.Has("device_model") || !query.Has("uc_param_str") || query.Get("uc_param_str") == "" {
				t.Errorf("official sort query missing _sort/device_model/uc_param_str: %v", query)
			}
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{"list":[]}}`))
		case "/account/info":
			profileCalls++
			_, _ = w.Write([]byte(`{"success":true,"data":{"nickname":"official-user"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cookies := []nativeCookie{
		{Name: "ctoken", Value: "guest", Domain: "pan.quark.cn"},
		{Name: "__kuus", Value: "issued-kuus", Domain: ".quark.cn"},
		{Name: "__uus", Value: "issued-uus", Domain: ".quark.cn"},
	}
	auth := &NativeAuth{KPS: "native-kps", Sign: "native-sign", VCode: "native-vcode"}
	client := NewClient(NewCookieStore(""), Options{
		Platform: PlatformDarwin, DriveBaseURL: srv.URL, PanBaseURL: srv.URL, AuthBaseURL: srv.URL, AllowInsecure: true,
	})
	acc, err := client.finishOfficialLogin(context.Background(), cookies, auth, "", "")
	if err != nil {
		t.Fatalf("validated native login: %v", err)
	}
	if acc.Nickname != "official-user" || acc.NativeAuth == nil || acc.NativeAuth.Sign != "native-sign" {
		t.Fatalf("account did not retain native auth: %#v", acc)
	}
	if sortCalls != 1 || profileCalls != 1 {
		t.Fatalf("sortCalls=%d profileCalls=%d", sortCalls, profileCalls)
	}
	guestOnly := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin, DriveBaseURL: srv.URL, PanBaseURL: srv.URL})
	_, err = guestOnly.finishOfficialLogin(context.Background(), cookies[:1], auth, "", "")
	var loginErr *LoginError
	if !errors.As(err, &loginErr) || loginErr.Stage != LoginStageCookie {
		t.Fatalf("guest cookies error = %T %v, want stage %s", err, err, LoginStageCookie)
	}
	if sortCalls != 1 {
		t.Fatalf("guest cookies reached Drive validation: calls=%d", sortCalls)
	}
}

func TestLegacyNativeCookiesStillPassDriveValidation(t *testing.T) {
	sortCalls, profileCalls := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1/clouddrive/file/sort":
			sortCalls++
			cookie := r.Header.Get("Cookie")
			if !strings.Contains(cookie, "__puus=session-value") || !strings.Contains(cookie, "__pus=pus-value") {
				t.Errorf("Drive validation did not receive legacy session cookies")
			}
			if strings.Contains(cookie, "__kuus") || strings.Contains(cookie, "__uus") {
				t.Errorf("visitor cookies leaked into legacy Go transport")
			}
			if r.Header.Get("X-U-SIGN-WG") != "" {
				t.Errorf("legacy session unexpectedly sent native WSG headers")
			}
			if r.URL.Query().Get("fr") != "mac" || r.URL.Query().Get("pr") != "qk_clouddrive" {
				t.Errorf("Drive validation used non-Mac profile: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{"list":[]}}`))
		case "/account/info":
			profileCalls++
			_, _ = w.Write([]byte(`{"success":true,"data":{"nickname":"native-user"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cookies := []nativeCookie{
		{Name: "ctoken", Value: "guest", Domain: "pan.quark.cn"},
		{Name: "__kuus", Value: "visitor", Domain: ".quark.cn"},
		{Name: "__puus", Value: "session-value", Domain: ".quark.cn"},
		{Name: "__pus", Value: "pus-value", Domain: "pan.quark.cn"},
	}
	client := NewClient(NewCookieStore(""), Options{
		Platform: PlatformDarwin, DriveBaseURL: srv.URL, PanBaseURL: srv.URL, AuthBaseURL: srv.URL, AllowInsecure: true,
	})
	acc, err := client.finishOfficialLogin(context.Background(), cookies, nil, "", "")
	if err != nil {
		t.Fatalf("validated legacy login: %v", err)
	}
	if acc.Nickname != "native-user" || sortCalls != 1 || profileCalls != 1 {
		t.Fatalf("account=%q sortCalls=%d profileCalls=%d", acc.Nickname, sortCalls, profileCalls)
	}
	if acc.NativeAuth != nil || client.NativeAuth() != nil {
		t.Fatal("legacy login acquired native auth headers")
	}
	guestOnly := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin, DriveBaseURL: srv.URL, PanBaseURL: srv.URL})
	_, err = guestOnly.finishOfficialLogin(context.Background(), cookies[:1], nil, "", "")
	var loginErr *LoginError
	if !errors.As(err, &loginErr) || loginErr.Stage != LoginStageCookie {
		t.Fatalf("guest cookies error = %T %v, want stage %s", err, err, LoginStageCookie)
	}
	if sortCalls != 1 {
		t.Fatalf("guest cookies reached Drive validation: calls=%d", sortCalls)
	}
}

func TestNativeCookieDiagnosticNeverIncludesValues(t *testing.T) {
	var poll officialPollEnvelope
	poll.Code = 0
	poll.Data.Status = 20000
	poll.Data.Data = []byte(`{"service_ticket":"SENSITIVE-TICKET-VALUE","uId":"SENSITIVE-UID","nested":{"nickname":"SENSITIVE-NICK"}}`)
	cookies := []nativeCookie{
		{Name: "__kuus", Value: "SENSITIVE-KUUS-VALUE", Domain: ".quark.cn"},
		{Name: "ctoken", Value: "SENSITIVE-GUEST-VALUE", Domain: "pan.quark.cn"},
		{Name: "bad name=leak", Value: "SENSITIVE-BAD", Domain: ".quark.cn"},
	}
	got := nativeCookieDiagnostic(poll, cookies)
	for _, want := range []string{"native code=0", "data.status=20000", "fields=nested,service_ticket,uId", "cookies=__kuus@.quark.cn,ctoken@pan.quark.cn"} {
		if !strings.Contains(got, want) {
			t.Errorf("diagnostic %q missing %q", got, want)
		}
	}
	for _, secret := range []string{"SENSITIVE", "TICKET-VALUE", "GUEST-VALUE", "bad name"} {
		if strings.Contains(got, secret) {
			t.Fatalf("diagnostic leaked value material %q: %q", secret, got)
		}
	}
}

// TestLiveOfficialNativeBridge is an opt-in REA/runtime check. It launches a
// fresh official macOS profile, requests a real QR token, confirms that the
// native poll returns its waiting state, and verifies cleanup. It never scans
// or prints a token/URL.
func TestLiveOfficialNativeBridge(t *testing.T) {
	if os.Getenv("QUARKDAV_LIVE_NATIVE_HELPER") != "1" {
		t.Skip("set QUARKDAV_LIVE_NATIVE_HELPER=1 to launch the installed official client")
	}
	if !OfficialLoginAvailable() {
		t.Skip("official macOS client is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	b, err := startOfficialBridge(ctx)
	if err != nil {
		t.Fatalf("start official bridge: %v", err)
	}
	profile := b.profile
	defer b.Close()
	var issued officialTokenEnvelope
	if err := b.evaluate(ctx, `chrome.account.getTokenForQrcodeLogin()`, &issued); err != nil {
		t.Fatalf("native token: %v", err)
	}
	token := issued.Data.Data.Token
	traceID := issued.Data.Data.TraceID
	if issued.Code != 0 || len(token) < 16 || len(traceID) < 8 {
		t.Fatalf("native token envelope: code=%d msg=%q tokenLen=%d traceLen=%d", issued.Code, issued.Msg, len(token), len(traceID))
	}
	desktop := liveOfficialProfile()
	qr, err := officialQRURLFor(desktop, token, traceID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(qr, desktop.qrURL+"?uc_param_str=&token=") || !strings.Contains(qr, "&platform="+desktop.qrPlatform) {
		t.Fatal("native token did not produce the official platform QR shape")
	}
	poll, err := b.pollQR(ctx, token)
	if err != nil {
		t.Fatalf("native poll: %v", err)
	}
	status, msg := classifyNativePoll(poll)
	if status != QRWaiting {
		t.Fatalf("fresh native QR state = %s, code=%d msg=%q; want waiting", status, poll.Code, msg)
	}
	cookies, err := b.allCookies(ctx)
	if err != nil {
		t.Fatalf("cookie readback: %v", err)
	}
	if legacyNativeSessionIssued(cookies) || modernNativeSessionIssued(cookies, cookies) {
		t.Fatal("fresh isolated profile unexpectedly has an authenticated session")
	}
	guestUser, err := b.readNativeAccount(ctx)
	if err != nil {
		t.Fatalf("native getUserInfo: %v", err)
	}
	if guestUser.Code != 0 || guestUser.Data == nil || guestUser.Data.loggedIn() || guestUser.Data.UID != "" || guestUser.Data.UIDWSG != "" {
		t.Fatal("fresh native profile reported a logged-in identity")
	}
	if state := b.nativeAccountDiagnostic(ctx); !strings.Contains(state, "nativeUserInfo.code=0") || !strings.Contains(state, "populated=") {
		t.Fatalf("unexpected guest account diagnostic: %q", state)
	}
	// Simulate a renderer reload/account-state transition closing the socket:
	// the bridge must reconnect to the same loopback port and keep working.
	_ = b.ws.Close()
	var reissued officialTokenEnvelope
	if err := b.evaluate(ctx, `chrome.account.getTokenForQrcodeLogin()`, &reissued); err != nil {
		t.Fatalf("native call after socket loss: %v", err)
	}
	if reissued.Code != 0 || len(reissued.Data.Data.Token) < 16 {
		t.Fatal("native account bridge did not recover after socket loss")
	}
	b.Close()
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("temporary official profile was not removed: %v", err)
	}
}

func lookupHeaderCI(headers map[string]string, name string) (string, bool) {
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return "", false
}

func safeProbeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func sortedKeys(v url.Values) []string {
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// TestLiveOfficialRendererHeaderProbe captures the request headers Chromium
// actually sends from the official renderer to first-party hosts. It runs the
// same listing URL as a guest (the server rejects it with 401) purely to
// observe the outgoing header set: client hints, Sec-Fetch metadata, cookie
// names for drive-pc.quark.cn, and whether the natively injected X-U headers
// are present. Cookie and X-U values are reduced to names/lengths; the page
// URL is logged without its query.
func TestLiveOfficialRendererHeaderProbe(t *testing.T) {
	if os.Getenv("QUARKDAV_LIVE_NATIVE_HELPER") == "" {
		t.Skip("set QUARKDAV_LIVE_NATIVE_HELPER=1 to probe the installed official client")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bridge, err := startOfficialBridge(ctx)
	if err != nil {
		t.Fatalf("start bridge: %v", err)
	}
	defer bridge.Close()

	if err := bridge.call(ctx, "Network.enable", nil, nil); err != nil {
		t.Fatalf("Network.enable: %v", err)
	}
	var pageURL string
	if err := bridge.evaluate(ctx, "location.href", &pageURL); err != nil {
		t.Logf("renderer page URL unavailable: %v", err)
	} else {
		t.Logf("renderer page: %s", safeProbeURL(pageURL))
	}

	q := driveSortQuery(rootFID, 1, listPageSize, 1, "file_type:asc,updated_at:desc")
	liveOfficialProfile().applyDriveDefaults(q)
	probeURL := DefaultDriveBase + "/1/clouddrive/file/sort?" + q.Encode()
	// Schedule an XHR after Runtime.evaluate has replied. callOnce discards
	// unrelated CDP events while waiting for its response id, so an immediate
	// request would have its requestWillBeSent event dropped here. The official
	// renderer's axios adapter uses XHR; the native header interception applies
	// to that transport (a plain fetch() gets blank X-U values).
	fire := fmt.Sprintf(
		`setTimeout(function(){var x=new XMLHttpRequest();x.open("GET",%s,true);x.withCredentials=true;x.onloadend=function(){};x.send()},300); "scheduled"`,
		strconv.Quote(probeURL),
	)
	if err := bridge.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    fire,
		"awaitPromise":  false,
		"returnByValue": true,
	}, nil); err != nil {
		t.Logf("fetch trigger: %v", err)
	}

	type captured struct {
		kind    string
		method  string
		url     string
		headers map[string]string
	}
	var got []captured
	firstParty := make(map[string]string) // requestId -> URL, first-party API dispatches only
	deadline := time.Now().Add(15 * time.Second)
	_ = bridge.ws.SetDeadline(deadline)
	for time.Now().Before(deadline) && len(got) < 12 {
		var frame struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := websocket.JSON.Receive(bridge.ws, &frame); err != nil {
			break
		}
		switch frame.Method {
		case "Network.requestWillBeSent":
			var ev struct {
				RequestID string `json:"requestId"`
				Request   struct {
					Method  string            `json:"method"`
					URL     string            `json:"url"`
					Headers map[string]string `json:"headers"`
				} `json:"request"`
			}
			if json.Unmarshal(frame.Params, &ev) != nil {
				continue
			}
			if !strings.Contains(ev.Request.URL, ".quark.cn") && !strings.Contains(ev.Request.URL, ".uc.cn") {
				continue
			}
			if strings.HasPrefix(ev.Request.URL, DefaultDriveBase+"/1/clouddrive/") {
				firstParty[ev.RequestID] = ev.Request.URL
				got = append(got, captured{"requestWillBeSent", ev.Request.Method, ev.Request.URL, ev.Request.Headers})
			}
		case "Network.requestWillBeSentExtraInfo":
			var ev struct {
				RequestID string            `json:"requestId"`
				Headers   map[string]string `json:"headers"`
			}
			if json.Unmarshal(frame.Params, &ev) != nil {
				continue
			}
			if apiURL, ok := firstParty[ev.RequestID]; ok {
				got = append(got, captured{"requestWillBeSentExtraInfo", "", apiURL, ev.Headers})
			}
		}
	}
	if len(got) == 0 {
		t.Fatal("no first-party requests captured from the official renderer")
	}
	for _, c := range got {
		names := make([]string, 0, len(c.headers))
		for k := range c.headers {
			names = append(names, k)
		}
		sort.Strings(names)
		if c.kind == "requestWillBeSentExtraInfo" {
			u, err := url.Parse(c.url)
			if err != nil {
				t.Logf("unparsable extra-info URL")
				continue
			}
			t.Logf("requestWillBeSentExtraInfo %s headerNames=%v", u.Path, names)
		} else {
			u, err := url.Parse(c.url)
			if err != nil {
				t.Logf("unparsable captured URL")
				continue
			}
			entryQuery := u.Query()
			for _, secretKey := range []string{"token", "cookie", "ticket", "sign", "kps", "vcode", "req_id"} {
				entryQuery.Del(secretKey)
			}
			t.Logf("request %s %s://%s%s queryKeys=%v headerNames=%v", c.method, u.Scheme, u.Host, u.Path, sortedKeys(entryQuery), names)
			if strings.Contains(u.Path, "/clouddrive/") && strings.Contains(u.Path, "list_categories") {
				t.Logf("official app API query values: %v", entryQuery)
			}
		}
		for _, k := range []string{
			"user-agent", "sec-ch-ua", "sec-ch-ua-mobile", "sec-ch-ua-platform",
			"sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
			"accept-language", "accept", "accept-encoding", "priority",
			"origin", "referer", "content-type",
		} {
			if v, ok := lookupHeaderCI(c.headers, k); ok {
				t.Logf("  %s: %s", k, v)
			}
		}
		if v, ok := lookupHeaderCI(c.headers, "cookie"); ok {
			var cookieNames []string
			for _, part := range strings.Split(v, ";") {
				if name, _, found := strings.Cut(strings.TrimSpace(part), "="); found && name != "" {
					cookieNames = append(cookieNames, name)
				}
			}
			t.Logf("  cookie names: %v", cookieNames)
		}
		for _, k := range []string{"x-u-kps-wg", "x-u-sign-wg", "x-u-vcode", "guid"} {
			if v, ok := lookupHeaderCI(c.headers, k); ok {
				t.Logf("  %s: present len=%d", k, len(v))
			}
		}
	}
}

func TestEncodeQueryAxiosKeepsOfficialRawSeparators(t *testing.T) {
	q := url.Values{}
	q.Set("_sort", "file_type:asc,updated_at:desc")
	q.Set("cat", "")
	q.Set("device_model", "MacBook Air")
	q.Set("pdir_fid", "0")
	got := encodeQueryAxios(q)
	want := "_sort=file_type:asc,updated_at:desc&cat=&device_model=MacBook+Air&pdir_fid=0"
	if got != want {
		t.Fatalf("encodeQueryAxios() = %q, want %q", got, want)
	}
}

func TestNativeValidationFailureCarriesRendererProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"status":403,"code":14007,"message":"data is forbidden :[parms forbid]"}`))
	}))
	defer srv.Close()
	cookies := []nativeCookie{
		{Name: "__kuus", Value: "issued-kuus", Domain: ".quark.cn"},
		{Name: "__uus", Value: "issued-uus", Domain: ".quark.cn"},
	}
	auth := &NativeAuth{KPS: "k", Sign: "s", VCode: "v"}
	client := NewClient(NewCookieStore(""), Options{
		Platform: PlatformDarwin, DriveBaseURL: srv.URL, AllowInsecure: true,
	})
	const probe = "rendererCompare[goenc=http200/code0 axraw=http403/code14007]"
	_, err := client.finishOfficialLogin(context.Background(), cookies, auth, "nick", probe)
	var loginErr *LoginError
	if !errors.As(err, &loginErr) || loginErr.Stage != LoginStageNativeValidation {
		t.Fatalf("error = %T %v, want native validation stage", err, err)
	}
	if loginErr.Message != probe {
		t.Fatalf("LoginError.Message = %q, want %q", loginErr.Message, probe)
	}
	var apiErr *APIError
	if !errors.As(loginErr.Err, &apiErr) || apiErr.Code != 14007 || apiErr.HTTPStatus != http.StatusForbidden {
		t.Fatalf("underlying error = %#v, want 403/14007", loginErr.Err)
	}
}

// TestLiveOfficialRendererSortProbe checks that the login-time diagnostic
// XHR path can read and natively decrypt a first-party Drive response. It is
// opt-in and only logs the value-free probe summary.
func TestLiveOfficialRendererSortProbe(t *testing.T) {
	if os.Getenv("QUARKDAV_LIVE_NATIVE_HELPER") == "" {
		t.Skip("set QUARKDAV_LIVE_NATIVE_HELPER=1 to probe the installed official client")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	bridge, err := startOfficialBridge(ctx)
	if err != nil {
		t.Fatalf("start bridge: %v", err)
	}
	defer bridge.Close()
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin})
	if runtime.GOOS == "windows" {
		c = NewClient(NewCookieStore(""), Options{Platform: PlatformWindowsDesktop})
	}
	goURL, axURL := c.sortProbeURLs()
	probe := runOfficialRendererSortProbe(ctx, bridge, goURL, axURL)
	got := probe.Summary
	t.Logf("guest renderer probe: %s (capturedHeaders=%d)", got, len(probe.Headers))
	if got == "" || !strings.Contains(got, "rendererCompare[") {
		t.Fatalf("unexpected probe result: %q", got)
	}
	if len(probe.Headers) == 0 || probe.Headers["cookie"] == "" || probe.Headers["user-agent"] == "" {
		t.Fatalf("probe did not capture outgoing Chromium headers: %v", sortedKeysFromHeaders(probe.Headers))
	}
}

func sortedKeysFromHeaders(h map[string]string) []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestCapturedOfficialHeadersAreAdoptedForGoValidation(t *testing.T) {
	var sawCookie, sawKPS, sawSign, sawVCode string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1/clouddrive/file/sort":
			sawCookie = r.Header.Get("Cookie")
			sawKPS = r.Header.Get("X-U-KPS-WG")
			sawSign = r.Header.Get("X-U-SIGN-WG")
			sawVCode = r.Header.Get("X-U-VCODE")
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{"list":[]}}`))
		case "/account/info":
			_, _ = w.Write([]byte(`{"success":true,"data":{"nickname":"captured"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cookies := []nativeCookie{
		{Name: "__kuus", Value: "old-kuus", Domain: ".quark.cn", Path: "/"},
		{Name: "__uus", Value: "old-uus", Domain: ".quark.cn", Path: "/"},
	}
	auth := &NativeAuth{KPS: "old-kps", Sign: "old-sign", VCode: "old-vcode"}
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin, DriveBaseURL: srv.URL, PanBaseURL: srv.URL, AuthBaseURL: srv.URL, AllowInsecure: true})
	probe := rendererProbeResult{
		Summary: "rendererCompare[goenc=http200/len=10502/enc=none/ct=json/ce=gzip/code=0/dec=skipped]",
		Success: true,
		Headers: map[string]string{
			"cookie":      "__kuus=new-kuus; __uus=new-uus",
			"x-u-kps-wg":  "new-kps",
			"x-u-sign-wg": "new-sign",
			"x-u-vcode":   "new-vcode",
			"user-agent":  DefaultMacUserAgent,
		},
	}
	acc, err := c.finishOfficialLoginWithProbe(context.Background(), cookies, auth, "captured", probe)
	if err != nil {
		t.Fatalf("finish with captured headers: %v", err)
	}
	if acc.Nickname != "captured" || acc.NativeAuth == nil || acc.NativeAuth.KPS != "new-kps" || acc.NativeAuth.Sign != "new-sign" || acc.NativeAuth.VCode != "new-vcode" {
		t.Fatalf("unexpected adopted auth/account: %#v", acc)
	}
	if sawCookie != "__kuus=new-kuus; __uus=new-uus" || sawKPS != "new-kps" || sawSign != "new-sign" || sawVCode != "new-vcode" {
		t.Fatalf("Go validation did not use captured headers: cookie=%q kps=%q sign=%q vcode=%q", sawCookie, sawKPS, sawSign, sawVCode)
	}
}

func TestCapturedHeaderRejectionFallsBackToOriginalNativeAuth(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/1/clouddrive/file/sort":
			calls = append(calls, r.Header.Get("X-U-KPS-WG"))
			if r.Header.Get("X-U-KPS-WG") == "captured-kps" {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"status":403,"code":14007,"message":"data is forbidden :[parms forbid]"}`))
				return
			}
			_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{"list":[]}}`))
		case "/account/info":
			_, _ = w.Write([]byte(`{"success":true,"data":{"nickname":"orig"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cookies := []nativeCookie{{Name: "__kuus", Value: "k", Domain: ".quark.cn"}, {Name: "__uus", Value: "u", Domain: ".quark.cn"}}
	auth := &NativeAuth{KPS: "orig-kps", Sign: "orig-sign", VCode: "orig-vcode"}
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin, DriveBaseURL: srv.URL, PanBaseURL: srv.URL, AuthBaseURL: srv.URL, AllowInsecure: true})
	probe := rendererProbeResult{
		Success: true,
		Headers: map[string]string{
			"cookie": "__kuus=k; __uus=u", "x-u-kps-wg": "captured-kps", "x-u-sign-wg": "captured-sign",
			"x-u-vcode": "captured-vcode", "user-agent": DefaultMacUserAgent,
		},
	}
	acc, err := c.finishOfficialLoginWithProbe(context.Background(), cookies, auth, "orig", probe)
	if err != nil {
		t.Fatalf("fallback validation failed: %v", err)
	}
	if len(calls) != 2 || calls[0] != "captured-kps" || calls[1] != "orig-kps" {
		t.Fatalf("X-U attempts = %v, want captured then original", calls)
	}
	if acc.NativeAuth == nil || acc.NativeAuth.KPS != "orig-kps" {
		t.Fatalf("retained native auth = %+v, want original", acc.NativeAuth)
	}
}
