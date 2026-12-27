package quark

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	fhttp "github.com/bogdanfinn/fhttp"
	fhttp2 "github.com/bogdanfinn/fhttp/http2"
	tls_client "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
	tls "github.com/bogdanfinn/utls"
)

// macChromeHeaderOrder is the exact regular-header order observed by
// decoding the HPACK HEADERS blocks of the official macOS Electron renderer
// (MITM diagnostic with a fresh temporary profile). Chromium does NOT emit
// these headers alphabetically. For a bodyless GET/XHR the wire order is:
//
//	:method :authority :scheme :path
//	sec-ch-ua-platform user-agent accept sec-ch-ua sec-ch-ua-mobile
//	x-u-kps-wg x-u-sign-wg x-u-vcode
//	sec-fetch-site sec-fetch-mode sec-fetch-dest
//	accept-encoding accept-language cookie cookie priority
//
// A request with a JSON body inserts content-length immediately after :path
// and content-type immediately after sec-ch-ua. cookie is split into one
// HTTP/2 field per cookie pair by fhttp (matching the official decoder).
var macChromeHeaderOrder = []string{
	"sec-ch-ua-platform",
	"user-agent",
	"accept",
	"sec-ch-ua",
	"sec-ch-ua-mobile",
	"x-u-kps-wg",
	"x-u-sign-wg",
	"x-u-vcode",
	"sec-fetch-site",
	"sec-fetch-mode",
	"sec-fetch-dest",
	"accept-encoding",
	"accept-language",
	"cookie",
	"priority",
}

var macChromePostHeaderOrder = []string{
	"content-length",
	"sec-ch-ua-platform",
	"user-agent",
	"accept",
	"sec-ch-ua",
	"content-type",
	"sec-ch-ua-mobile",
	"x-u-kps-wg",
	"x-u-sign-wg",
	"x-u-vcode",
	"sec-fetch-site",
	"sec-fetch-mode",
	"sec-fetch-dest",
	"accept-encoding",
	"accept-language",
	"cookie",
	"priority",
}

// electronChrome130Profile reproduces the TLS ClientHello actually emitted
// by the installed macOS Electron/Chromium 130 renderer (captured through a
// loopback CONNECT proxy). It is intentionally not tls-client's stock
// Chrome_131 profile: the Electron request has no certificate-compression
// extension, no PQ key share, ALPN ordered http/1.1 then h2, and includes
// the GREASE ECH extension. Extension order is randomized per connection via
// WithRandomTLSExtensionOrder, as observed on six official handshakes.
func electronChrome130Profile() profiles.ClientProfile {
	base := profiles.Chrome_131
	hello := tls.ClientHelloID{
		Client:               "Chrome",
		RandomExtensionOrder: true,
		Version:              "130-electron",
		SpecFactory: func() (tls.ClientHelloSpec, error) {
			return tls.ClientHelloSpec{
				CipherSuites: []uint16{
					tls.GREASE_PLACEHOLDER,
					tls.TLS_AES_128_GCM_SHA256,
					tls.TLS_AES_256_GCM_SHA384,
					tls.TLS_CHACHA20_POLY1305_SHA256,
					tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
					tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
					tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
					tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
					tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
					tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
					tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
					tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
					tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
					tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
					tls.TLS_RSA_WITH_AES_128_CBC_SHA,
					tls.TLS_RSA_WITH_AES_256_CBC_SHA,
				},
				CompressionMethods: []uint8{tls.CompressionNone},
				Extensions: []tls.TLSExtension{
					&tls.UtlsGREASEExtension{},
					&tls.SNIExtension{},
					&tls.SCTExtension{},
					&tls.ALPNExtension{AlpnProtocols: []string{"http/1.1", "h2"}},
					&tls.RenegotiationInfoExtension{Renegotiation: tls.RenegotiateOnceAsClient},
					&tls.SupportedPointsExtension{SupportedPoints: []byte{tls.PointFormatUncompressed}},
					&tls.ExtendedMasterSecretExtension{},
					&tls.PSKKeyExchangeModesExtension{Modes: []uint8{tls.PskModeDHE}},
					&tls.KeyShareExtension{KeyShares: []tls.KeyShare{
						{Group: tls.CurveID(tls.GREASE_PLACEHOLDER), Data: []byte{0}},
						{Group: tls.X25519},
					}},
					&tls.ApplicationSettingsExtension{
						CodePoint:          tls.ExtensionALPSOld,
						SupportedProtocols: []string{"h2"},
					},
					&tls.SupportedCurvesExtension{Curves: []tls.CurveID{
						tls.GREASE_PLACEHOLDER,
						tls.X25519,
						tls.CurveP256,
						tls.CurveP384,
					}},
					&tls.SupportedVersionsExtension{Versions: []uint16{
						tls.GREASE_PLACEHOLDER,
						tls.VersionTLS13,
						tls.VersionTLS12,
					}},
					tls.BoringGREASEECH(),
					&tls.SignatureAlgorithmsExtension{SupportedSignatureAlgorithms: []tls.SignatureScheme{
						tls.ECDSAWithP256AndSHA256,
						tls.PSSWithSHA256,
						tls.PKCS1WithSHA256,
						tls.ECDSAWithP384AndSHA384,
						tls.PSSWithSHA384,
						tls.PKCS1WithSHA384,
						tls.PSSWithSHA512,
						tls.PKCS1WithSHA512,
					}},
					&tls.StatusRequestExtension{},
					&tls.SessionTicketExtension{},
					&tls.UtlsGREASEExtension{},
				},
			}, nil
		},
	}
	// MITM capture of the official Electron renderer (with
	// --ignore-certificate-errors only in an isolated diagnostic profile)
	// showed the client preface exactly as:
	//   SETTINGS [1:65536, 2:0, 4:6291456, 6:262144]
	//   WINDOW_UPDATE 15663105
	//   HEADERS priority Exclusive=true StreamDep=0 Weight=219 (raw dep 0x80000000)
	// The stock profile leaves HeaderPriority nil, so fhttp falls back to
	// Weight=255 — a distinct Akamai HTTP/2 fingerprint. Pin the observed
	// 219 explicitly while reusing Chrome's SETTINGS and pseudo order.
	headerPriority := &fhttp2.PriorityParam{
		StreamDep: 0,
		Exclusive: true,
		Weight:    219,
	}
	return profiles.NewClientProfile(
		hello,
		base.GetSettings(),
		base.GetSettingsOrder(),
		base.GetPseudoHeaderOrder(),
		base.GetConnectionFlow(),
		base.GetPriorities(),
		headerPriority,
	)
}

// firstPartyChromeTransport sends production macOS first-party HTTPS requests
// through the same TLS + HTTP/2 fingerprint as the installed official
// Electron/Chromium 130 renderer (electronChrome130Profile). Chromium's HTTP/2
// SETTINGS, WINDOW_UPDATE and pseudo-header order come from the profile.
//
// Anything that is not an https quark.cn/uc.cn request (httptest servers,
// custom gateways, CDN/OSS hosts) is delegated unchanged to the standard Go
// transport. The Go client still owns cookies, headers, query encoding,
// response validation, retries and error handling; this layer only changes
// the wire-level TLS/HTTP2 fingerprint that Go's crypto/tls does not match.
type firstPartyChromeTransport struct {
	fallback http.RoundTripper
	// rendererPlatform selects the closest wire profile when a saved native
	// session has no attached renderer yet: macOS uses the captured Electron
	// Chrome 130 profile, Windows uses the closest stock Chrome profile while
	// the official browser bridge remains the primary Windows transport.
	rendererPlatform string

	// Browser-bridge mode: production macOS first-party API requests are
	// executed by the installed official Electron renderer via XHR. The
	// bridge is either the still-logged-in QR bridge attached after login or
	// a fresh isolated guest renderer with saved cookies/X-U injected by CDP.
	bridgeMu    sync.Mutex
	bridge      browserBridge
	bridgeOwned bool
	factory     browserBridgeFactory
	store       *CookieStore
	authFn      func() NativeAuth
	xhrMu       sync.Mutex

	// TLS impersonation fallback for non-bridge calls/tests.
	once   sync.Once
	client tls_client.HttpClient
	err    error
}

func newFirstPartyChromeTransport(fallback http.RoundTripper) *firstPartyChromeTransport {
	return &firstPartyChromeTransport{fallback: fallback}
}

func (t *firstPartyChromeTransport) bridgeModeEnabled() bool {
	t.bridgeMu.Lock()
	defer t.bridgeMu.Unlock()
	return t.bridge != nil || t.factory != nil
}

func (t *firstPartyChromeTransport) ensureBridge(ctx context.Context) (browserBridge, error) {
	t.bridgeMu.Lock()
	defer t.bridgeMu.Unlock()
	if t.bridge != nil {
		return t.bridge, nil
	}
	if t.factory == nil {
		return nil, nil
	}
	var auth NativeAuth
	if t.authFn != nil {
		auth = t.authFn()
	}
	b, err := t.factory(ctx, t.store, auth)
	if err != nil {
		return nil, err
	}
	t.bridge = b
	t.bridgeOwned = true
	return b, nil
}

func (t *firstPartyChromeTransport) attachBridge(b browserBridge) {
	t.bridgeMu.Lock()
	t.bridge = b
	t.bridgeOwned = true
	t.bridgeMu.Unlock()
}

// disableOfficialBridgeFactory permanently clears lazy official-client
// creation on this transport. The independent native login calls this before
// any post-login API request so it can never spawn the installed client.
func (t *firstPartyChromeTransport) disableOfficialBridgeFactory() {
	t.bridgeMu.Lock()
	t.factory = nil
	t.bridgeMu.Unlock()
}

func (t *firstPartyChromeTransport) detachBridge() {
	t.bridgeMu.Lock()
	t.bridge = nil
	t.bridgeOwned = false
	t.bridgeMu.Unlock()
}

func (t *firstPartyChromeTransport) closeBridge() {
	t.bridgeMu.Lock()
	b := t.bridge
	owned := t.bridgeOwned
	t.bridge = nil
	t.bridgeOwned = false
	t.bridgeMu.Unlock()
	if owned && b != nil {
		b.Close()
	}
}

func (t *firstPartyChromeTransport) roundTripViaBridge(req *http.Request, b browserBridge) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(req.Body, 64<<20))
		_ = req.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("read bridge request body: %w", err)
		}
	}
	// The official renderer serializes XHRs itself; serialize our CDP
	// evaluations because the minimal DevTools client has one in flight.
	t.xhrMu.Lock()
	status, respBody, ct, err := b.fetchXHR(req.Context(), req.Method, req.URL.String(), body, req.Header.Get("Content-Type"))
	if err != nil {
		t.xhrMu.Unlock()
		return nil, err
	}
	cookieChanged := false
	if t.store != nil {
		if syncer, ok := b.(interface {
			syncCookies(context.Context, *CookieStore, bool) bool
		}); ok {
			var auth NativeAuth
			if t.authFn != nil {
				auth = t.authFn()
			}
			cookieChanged = syncer.syncCookies(req.Context(), t.store, auth.Complete())
		}
	}
	t.xhrMu.Unlock()
	header := make(http.Header)
	if ct != "" {
		header.Set("Content-Type", ct)
	} else {
		header.Set("Content-Type", "application/json")
	}
	if cookieChanged {
		// Internal signal so doJSON can treat a browser-jar rotation as a
		// cookie change and retry a 401 exactly like a Set-Cookie response.
		header.Set("X-Quarkdav-Bridge-Cookie-Changed", "1")
	}
	// XHR exposes already-decoded text (HTTP content-encoding and the native
	// WG response encoding are handled inside Chromium), so this synthetic
	// response has no Content-Encoding and doJSON must not decode it again.
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		StatusCode:    status,
		Proto:         "HTTP/2.0",
		ProtoMajor:    2,
		ProtoMinor:    0,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(respBody)),
		ContentLength: int64(len(respBody)),
		Request:       req,
	}, nil
}

func (t *firstPartyChromeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !chromeEligibleURL(req.URL) {
		return t.fallback.RoundTrip(req)
	}
	if t.bridgeModeEnabled() {
		b, err := t.ensureBridge(req.Context())
		if err != nil {
			return nil, fmt.Errorf("official renderer transport: %w", err)
		}
		if b == nil {
			return nil, ErrOfficialLoginUnavailable
		}
		return t.roundTripViaBridge(req, b)
	}
	t.once.Do(func() {
		clientProfile := electronChrome130Profile()
		if t.rendererPlatform == "windows" {
			clientProfile = profiles.Chrome_133
		}
		t.client, t.err = tls_client.NewHttpClient(
			tls_client.NewNoopLogger(),
			tls_client.WithClientProfile(clientProfile),
			tls_client.WithRandomTLSExtensionOrder(),
			tls_client.WithTimeoutSeconds(60),
			tls_client.WithNotFollowRedirects(),
			// The Quark client owns decompression so explicit browser
			// Accept-Encoding values (br/zstd/gzip) are decoded centally.
			tls_client.WithTransportOptions(&tls_client.TransportOptions{
				DisableCompression: true,
				// Every Go API call starts as stream 1 on a fresh HTTP/2
				// connection, matching Chrome's first HEADERS priority
				// (Exclusive=true, StreamDep=0, Weight=219). Reused streams
				// would carry fhttp's fixed StreamDep=0 instead of Chrome's
				// dependency-chain shape.
				DisableKeepAlives:   true,
				MaxIdleConnsPerHost: 8,
			}),
		)
	})
	if t.err != nil {
		return nil, fmt.Errorf("initialize Chromium transport: %w", t.err)
	}
	var body io.Reader
	if req.Body != nil {
		body = req.Body
	}
	freq, err := fhttp.NewRequestWithContext(req.Context(), req.Method, req.URL.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build Chromium request: %w", err)
	}
	freq.ContentLength = req.ContentLength
	if req.Host != "" {
		freq.Host = req.Host
	}
	for key, values := range req.Header {
		if strings.EqualFold(key, "Host") {
			continue
		}
		for _, value := range values {
			freq.Header.Add(key, value)
		}
	}
	order := macChromeHeaderOrder
	if _, hasBodyType := freq.Header["Content-Type"]; hasBodyType {
		order = macChromePostHeaderOrder
	}
	freq.Header[fhttp.HeaderOrderKey] = append([]string(nil), order...)
	fresp, err := t.client.Do(freq)
	if err != nil {
		return nil, err
	}
	return fhttpResponseToNetHTTP(fresp, req), nil
}

func chromeEligibleURL(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	return host == "quark.cn" || strings.HasSuffix(host, ".quark.cn") ||
		host == "uc.cn" || strings.HasSuffix(host, ".uc.cn")
}

func fhttpResponseToNetHTTP(src *fhttp.Response, req *http.Request) *http.Response {
	out := &http.Response{
		Status:           src.Status,
		StatusCode:       src.StatusCode,
		Proto:            src.Proto,
		ProtoMajor:       src.ProtoMajor,
		ProtoMinor:       src.ProtoMinor,
		Header:           make(http.Header, len(src.Header)),
		Body:             src.Body,
		ContentLength:    src.ContentLength,
		TransferEncoding: append([]string(nil), src.TransferEncoding...),
		Close:            src.Close,
		Uncompressed:     src.Uncompressed,
		Request:          req,
	}
	for key, values := range src.Header {
		out.Header[http.CanonicalHeaderKey(key)] = append([]string(nil), values...)
	}
	if src.Trailer != nil {
		out.Trailer = make(http.Header, len(src.Trailer))
		for key, values := range src.Trailer {
			out.Trailer[http.CanonicalHeaderKey(key)] = append([]string(nil), values...)
		}
	}
	return out
}
