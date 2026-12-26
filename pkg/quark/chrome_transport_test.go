package quark

import (
	"context"
	"net/url"
	"reflect"
	"strings"
	"testing"

	tls "github.com/bogdanfinn/utls"
)

func TestChromeEligibleURLOnlyImpersonatesProductionFirstPartyHTTPS(t *testing.T) {
	eligible := []string{
		"https://drive-pc.quark.cn/1/clouddrive/file/sort",
		"https://drive-member.quark.cn/1/clouddrive/member",
		"https://pan.quark.cn/account/info",
		"https://quark.cn/",
		"https://uop.quark.cn/",
		"https://access-open.uc.cn/",
	}
	for _, raw := range eligible {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if !chromeEligibleURL(u) {
			t.Errorf("chromeEligibleURL(%s) = false, want true", raw)
		}
	}
	ineligible := []string{
		"http://drive-pc.quark.cn/1/clouddrive/file/sort",
		"http://127.0.0.1:1234/1/clouddrive/file/sort",
		"https://example.com/",
		"https://evilquark.cn/",
		"https://quark.cn.example.com/",
	}
	for _, raw := range ineligible {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if chromeEligibleURL(u) {
			t.Errorf("chromeEligibleURL(%s) = true, want false", raw)
		}
	}
}

func TestMacChromeHeaderOrderMatchesCapturedRenderer(t *testing.T) {
	wantGet := []string{
		"sec-ch-ua-platform", "user-agent", "accept", "sec-ch-ua", "sec-ch-ua-mobile",
		"x-u-kps-wg", "x-u-sign-wg", "x-u-vcode",
		"sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
		"accept-encoding", "accept-language", "cookie", "priority",
	}
	if !reflect.DeepEqual(macChromeHeaderOrder, wantGet) {
		t.Fatalf("GET header order = %v, want %v", macChromeHeaderOrder, wantGet)
	}
	wantPost := []string{
		"content-length", "sec-ch-ua-platform", "user-agent", "accept", "sec-ch-ua",
		"content-type", "sec-ch-ua-mobile",
		"x-u-kps-wg", "x-u-sign-wg", "x-u-vcode",
		"sec-fetch-site", "sec-fetch-mode", "sec-fetch-dest",
		"accept-encoding", "accept-language", "cookie", "priority",
	}
	if !reflect.DeepEqual(macChromePostHeaderOrder, wantPost) {
		t.Fatalf("POST header order = %v, want %v", macChromePostHeaderOrder, wantPost)
	}
}

func TestElectronChrome130ProfileMatchesCapturedHelloShape(t *testing.T) {
	profile := electronChrome130Profile()
	hp := profile.GetHeaderPriority()
	if hp == nil || !hp.Exclusive || hp.StreamDep != 0 || hp.Weight != 219 {
		t.Fatalf("HEADERS priority = %+v, want Exclusive=true StreamDep=0 Weight=219", hp)
	}
	spec, err := profile.GetClientHelloSpec()
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.CipherSuites) != 16 {
		t.Fatalf("cipher count = %d, want 16", len(spec.CipherSuites))
	}
	if len(spec.Extensions) != 17 {
		t.Fatalf("extension count = %d, want 17 (15 standard + 2 GREASE)", len(spec.Extensions))
	}
	sawALPN, sawKeyShare, sawECH := false, false, false
	for _, ext := range spec.Extensions {
		switch e := ext.(type) {
		case *tls.UtlsCompressCertExtension:
			t.Fatal("Electron Chrome130 hello must not include certificate compression")
		case *tls.ALPNExtension:
			sawALPN = true
			if !reflect.DeepEqual(e.AlpnProtocols, []string{"http/1.1", "h2"}) {
				t.Fatalf("ALPN = %v, want [http/1.1 h2]", e.AlpnProtocols)
			}
		case *tls.KeyShareExtension:
			sawKeyShare = true
			if len(e.KeyShares) != 2 {
				t.Fatalf("key shares = %d, want GREASE + X25519", len(e.KeyShares))
			}
		case *tls.GREASEEncryptedClientHelloExtension:
			sawECH = true
		}
	}
	if !sawALPN || !sawKeyShare || !sawECH {
		t.Fatalf("missing captured hello parts: alpn=%v keyshare=%v ech=%v", sawALPN, sawKeyShare, sawECH)
	}
}

type fakeBrowserBridge struct {
	calls  int
	method string
	url    string
	body   string
	closed bool
	status int
	resp   string
	ct     string
}

func (f *fakeBrowserBridge) fetchXHR(_ context.Context, method, rawURL string, body []byte, contentType string) (int, []byte, string, error) {
	f.calls++
	f.method = method
	f.url = rawURL
	f.body = string(body)
	if f.status == 0 {
		f.status = 200
	}
	if f.ct == "" {
		f.ct = "application/json"
	}
	if f.resp == "" {
		f.resp = `{"status":200,"code":0,"data":{"list":[]}}`
	}
	return f.status, []byte(f.resp), f.ct, nil
}

func (f *fakeBrowserBridge) Close() { f.closed = true }

func TestAttachedBrowserBridgeValidatesDriveAndClosesWithClient(t *testing.T) {
	c := NewClient(NewCookieStore("__kuus=a; __uus=b"), Options{Platform: PlatformDarwin, NativeAuth: &NativeAuth{KPS: "k", Sign: "s", VCode: "v"}})
	// Do not let the factory start a real official process in this unit test.
	rt, ok := c.apiClient.Transport.(*firstPartyChromeTransport)
	if !ok {
		t.Fatalf("transport = %T, want *firstPartyChromeTransport", c.apiClient.Transport)
	}
	bridge := &fakeBrowserBridge{}
	if !c.attachOfficialBridge(bridge) {
		t.Fatal("attachOfficialBridge returned false")
	}
	if err := c.ValidateSession(context.Background()); err != nil {
		t.Fatalf("ValidateSession through bridge: %v", err)
	}
	if bridge.calls != 1 || bridge.method != "GET" || !strings.Contains(bridge.url, "/1/clouddrive/file/sort?") {
		t.Fatalf("bridge request calls=%d method=%q url=%q", bridge.calls, bridge.method, bridge.url)
	}
	if got, ok := rt.bridge.(*fakeBrowserBridge); !ok || got != bridge {
		t.Fatal("transport did not retain attached bridge")
	}
	c.Close()
	if !bridge.closed {
		t.Fatal("Client.Close did not close its owned browser bridge")
	}
	c.Close() // idempotent
}

func TestBrowserBridgePreservesPostBodyAndDecodedResponse(t *testing.T) {
	c := NewClient(NewCookieStore(""), Options{Platform: PlatformDarwin})
	bridge := &fakeBrowserBridge{resp: `{"status":200,"code":0,"data":{"ok":true}}`}
	c.attachOfficialBridge(bridge)
	env, err := c.doJSON(context.Background(), "POST", "/1/clouddrive/file", url.Values{}, map[string]any{"pdir_fid": "0"})
	if err != nil {
		t.Fatalf("doJSON through bridge: %v", err)
	}
	if string(env.Data) != `{"ok":true}` {
		t.Fatalf("data = %s", env.Data)
	}
	if bridge.method != "POST" || bridge.body != `{"pdir_fid":"0"}` {
		t.Fatalf("bridge POST method=%q body=%q", bridge.method, bridge.body)
	}
	c.Close()
}
