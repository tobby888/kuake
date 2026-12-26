package dav_test

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/kuake/quarkdav/internal/dav"
)

// newDownloadModeEnv rebuilds the handler with an explicit delivery mode and
// a captured log buffer while reusing the logged-in mock environment.
func newDownloadModeEnv(t *testing.T, mode dav.DownloadMode, withAuth bool) (*env, *bytes.Buffer) {
	t.Helper()
	e := newEnv(t, false, withAuth)
	logs := &bytes.Buffer{}
	e.handler = dav.NewHandler(e.fs, dav.ServerOptions{
		Username:     e.username,
		Password:     e.password,
		Logger:       log.New(logs, "", 0),
		DownloadMode: mode,
	})
	e.ts.Close()
	e.ts = httptest.NewServer(e.handler)
	t.Cleanup(e.ts.Close)
	return e, logs
}

// noRedirectClient behaves like a WebDAV client that reports the 302 itself
// instead of silently following the Location header.
func noRedirectClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

func doRaw(t *testing.T, client *http.Client, req *http.Request) (*http.Response, []byte) {
	t.Helper()
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp, body
}

func TestParseDownloadMode(t *testing.T) {
	cases := []struct {
		in      string
		want    dav.DownloadMode
		wantErr bool
	}{
		{"", dav.DownloadRelay, false},
		{"relay", dav.DownloadRelay, false},
		{"RELAY", dav.DownloadRelay, false},
		{"proxy", dav.DownloadRelay, false},
		{"中转", dav.DownloadRelay, false},
		{"redirect", dav.DownloadRedirect, false},
		{" 302 ", dav.DownloadRedirect, false},
		{"redirect302", dav.DownloadRedirect, false},
		{"Redirect", dav.DownloadRedirect, false},
		{"重定向", dav.DownloadRedirect, false},
		{"bogus", dav.DownloadRelay, true},
		{"30x", dav.DownloadRelay, true},
	}
	for _, tc := range cases {
		got, err := dav.ParseDownloadMode(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ParseDownloadMode(%q) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseDownloadMode(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	if dav.DownloadRelay.String() != "relay" || dav.DownloadRedirect.String() != "redirect" {
		t.Fatalf("unexpected mode names: %q %q", dav.DownloadRelay, dav.DownloadRedirect)
	}
}

func TestRedirectModeReturns302WithoutContactingCDN(t *testing.T) {
	e, logs := newDownloadModeEnv(t, dav.DownloadRedirect, true)
	data := patternBytes(4096)
	fid := e.mock.CreateFile("0", "movie.bin", data)
	e.client.InvalidateCache()
	// Even when the CDN would redirect or fail, redirect mode must only hand
	// out the signed URL and never fetch a byte from the CDN itself.
	e.mock.SetCDNRedirect(true)
	e.mock.SetCDNFailStatus(http.StatusForbidden)

	c := noRedirectClient()
	do := func(method, rng string) (*http.Response, []byte) {
		req := e.req(t, method, "/movie.bin", nil, true)
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		return doRaw(t, c, req)
	}
	wantLoc := e.mock.URL + "/cdn/" + url.PathEscape(fid) + "?sig=1"

	resp, body := do(http.MethodGet, "bytes=10-19")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("redirect GET = %d %q, want 302", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Location"); got != wantLoc {
		t.Fatalf("Location = %q, want signed CDN URL %q", got, wantLoc)
	}
	if len(body) != 0 {
		t.Fatalf("redirect GET body = %q, want empty", body)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("redirect Cache-Control = %q, want no-store", got)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("redirect Referrer-Policy = %q, want no-referrer", got)
	}
	if got := resp.Header.Get("Content-Range"); got != "" {
		t.Fatalf("redirect response kept Content-Range %q", got)
	}
	if got := e.mock.DownloadRequestCount(); got != 1 {
		t.Fatalf("signed-URL requests after first GET = %d, want 1", got)
	}
	if got := e.mock.CDNGetCount(); got != 0 {
		t.Fatalf("CDN requests from redirect mode = %d, want 0", got)
	}

	resp, body = do(http.MethodHead, "")
	if resp.StatusCode != http.StatusFound || len(body) != 0 {
		t.Fatalf("redirect HEAD = %d body=%q, want 302 with empty body", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Location"); got != wantLoc {
		t.Fatalf("HEAD Location = %q, want %q", got, wantLoc)
	}
	resp, body = do(http.MethodGet, "")
	if resp.StatusCode != http.StatusFound || len(body) != 0 {
		t.Fatalf("second redirect GET = %d body=%q, want 302 with empty body", resp.StatusCode, body)
	}
	if got := e.mock.DownloadRequestCount(); got != 1 {
		t.Fatalf("signed-URL requests after reusing the cached link = %d, want 1", got)
	}
	if got := e.mock.CDNGetCount(); got != 0 {
		t.Fatalf("CDN requests after three redirects = %d, want 0", got)
	}

	logText := logs.String()
	if got := strings.Count(logText, "-> 302"); got != 3 {
		t.Fatalf("access log has %d 302 entries, want 3:\n%s", got, logText)
	}
	for _, secret := range []string{"/cdn/", "sig=1", wantLoc} {
		if strings.Contains(logText, secret) {
			t.Fatalf("redirect log leaked signed URL material %q:\n%s", secret, logText)
		}
	}
}

func TestRedirectLocationIsDirectlyUsableWithQuarkCookie(t *testing.T) {
	e, _ := newDownloadModeEnv(t, dav.DownloadRedirect, false)
	data := patternBytes(2048)
	e.mock.CreateFile("0", "clip.bin", data)
	e.client.InvalidateCache()
	e.mock.SetRequireCDNCookie(true)
	c := noRedirectClient()

	req := e.req(t, http.MethodGet, "/clip.bin", nil, false)
	req.Header.Set("Range", "bytes=100-299")
	resp, body := doRaw(t, c, req)
	if resp.StatusCode != http.StatusFound || len(body) != 0 {
		t.Fatalf("redirect GET = %d body=%q, want 302", resp.StatusCode, body)
	}
	location := resp.Header.Get("Location")
	if location == "" {
		t.Fatal("redirect response has no Location")
	}
	if got := e.mock.CDNGetCount(); got != 0 {
		t.Fatalf("server contacted CDN %d times, want 0", got)
	}

	// The signed URL alone is not enough: Quark's CDN also validates the
	// account Cookie. A client without it is rejected by the CDN directly.
	bareReq, err := http.NewRequest(http.MethodGet, location, nil)
	if err != nil {
		t.Fatal(err)
	}
	bareReq.Header.Set("Range", "bytes=100-299")
	bareResp, _ := doRaw(t, c, bareReq)
	if bareResp.StatusCode != http.StatusPreconditionFailed {
		t.Fatalf("direct CDN GET without Cookie = %d, want mock 412", bareResp.StatusCode)
	}

	// A client that can present the Quark account Cookie, as the official
	// desktop client does, downloads directly from the CDN after the 302.
	goodReq, err := http.NewRequest(http.MethodGet, location, nil)
	if err != nil {
		t.Fatal(err)
	}
	goodReq.Header.Set("Range", "bytes=100-299")
	goodReq.Header.Set("Cookie", e.client.Store().Header())
	goodResp, goodBody := doRaw(t, c, goodReq)
	if goodResp.StatusCode != http.StatusPartialContent {
		t.Fatalf("direct CDN GET with Cookie = %d %q, want 206", goodResp.StatusCode, goodBody)
	}
	if !bytes.Equal(goodBody, data[100:300]) {
		t.Fatalf("direct CDN Range body mismatch: got %d bytes", len(goodBody))
	}
	if got := e.mock.DownloadRequestCount(); got != 1 {
		t.Fatalf("signed-URL requests = %d, want 1", got)
	}
}

func TestRedirectModeAuthenticatesBeforeResolvingLink(t *testing.T) {
	e, _ := newDownloadModeEnv(t, dav.DownloadRedirect, true)
	e.mock.CreateFile("0", "secret.bin", patternBytes(512))
	e.client.InvalidateCache()
	c := noRedirectClient()

	for _, method := range []string{http.MethodGet, http.MethodHead} {
		resp, _ := doRaw(t, c, e.req(t, method, "/secret.bin", nil, false))
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("unauthenticated redirect %s = %d, want 401", method, resp.StatusCode)
		}
		if resp.Header.Get("Location") != "" {
			t.Fatalf("unauthenticated redirect %s exposed Location %q", method, resp.Header.Get("Location"))
		}
		if !strings.Contains(resp.Header.Get("WWW-Authenticate"), "Basic") {
			t.Fatalf("missing Basic challenge on redirect %s", method)
		}

		wrong := e.req(t, method, "/secret.bin", nil, false)
		wrong.SetBasicAuth("alice", "wrong-password")
		resp, _ = doRaw(t, c, wrong)
		if resp.StatusCode != http.StatusUnauthorized || resp.Header.Get("Location") != "" {
			t.Fatalf("wrong-password redirect %s = %d Location=%q, want 401 without Location", method, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if got := e.mock.DownloadRequestCount(); got != 0 {
		t.Fatalf("signed-URL requests before successful auth = %d, want 0", got)
	}
	if got := e.mock.CDNGetCount(); got != 0 {
		t.Fatalf("CDN requests before successful auth = %d, want 0", got)
	}

	resp, _ := doRaw(t, c, e.req(t, http.MethodGet, "/secret.bin", nil, true))
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") == "" {
		t.Fatalf("authenticated redirect GET = %d Location=%q, want 302 with Location", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := e.mock.DownloadRequestCount(); got != 1 {
		t.Fatalf("signed-URL requests after successful auth = %d, want 1", got)
	}
}

func TestRedirectModeKeepsNonFileSemantics(t *testing.T) {
	e, logs := newDownloadModeEnv(t, dav.DownloadRedirect, false)
	e.mock.CreateFolder("0", "docs")
	e.mock.CreateFile("0", "empty.txt", nil)
	e.client.InvalidateCache()
	c := noRedirectClient()

	for _, p := range []string{"/", "/docs"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			resp, _ := doRaw(t, c, e.req(t, method, p, nil, false))
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("%s %s in redirect mode = %d, want 405", method, p, resp.StatusCode)
			}
			if resp.Header.Get("Location") != "" {
				t.Fatalf("%s %s in redirect mode unexpectedly returned Location %q", method, p, resp.Header.Get("Location"))
			}
		}
	}

	resp, body := doRaw(t, c, e.req(t, http.MethodGet, "/empty.txt", nil, false))
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.Header.Get("Location") != "" {
		t.Fatalf("GET empty file in redirect mode = %d body=%q Location=%q, want 200 empty without Location", resp.StatusCode, body, resp.Header.Get("Location"))
	}
	resp, body = doRaw(t, c, e.req(t, http.MethodHead, "/empty.txt", nil, false))
	if resp.StatusCode != http.StatusOK || len(body) != 0 || resp.Header.Get("Location") != "" {
		t.Fatalf("HEAD empty file in redirect mode = %d body=%q Location=%q, want 200 empty without Location", resp.StatusCode, body, resp.Header.Get("Location"))
	}

	resp, body = doRaw(t, c, e.req(t, http.MethodGet, "/missing.txt", nil, false))
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get("Location") != "" || !strings.Contains(string(body), "download not found") {
		t.Fatalf("GET missing file in redirect mode = %d %q Location=%q", resp.StatusCode, body, resp.Header.Get("Location"))
	}
	resp, body = doRaw(t, c, e.req(t, http.MethodHead, "/missing.txt", nil, false))
	if resp.StatusCode != http.StatusNotFound || len(body) != 0 || resp.Header.Get("Location") != "" {
		t.Fatalf("HEAD missing file in redirect mode = %d body=%q Location=%q", resp.StatusCode, body, resp.Header.Get("Location"))
	}
	if got := e.mock.DownloadRequestCount(); got != 0 {
		t.Fatalf("signed-URL requests for directories/empty/missing paths = %d, want 0", got)
	}
	if got := e.mock.CDNGetCount(); got != 0 {
		t.Fatalf("CDN requests for directories/empty/missing paths = %d, want 0", got)
	}
	logText := logs.String()
	for _, want := range []string{"[dav] error GET /missing.txt", "-> 404", "[dav] error HEAD /missing.txt"} {
		if !strings.Contains(logText, want) {
			t.Fatalf("redirect fallback log missing %q:\n%s", want, logText)
		}
	}
}

func TestRedirectModeMapsUpstreamDownloadErrors(t *testing.T) {
	e, logs := newDownloadModeEnv(t, dav.DownloadRedirect, false)
	e.mock.CreateFile("0", "movie.mp4", patternBytes(512))
	e.client.InvalidateCache()
	c := noRedirectClient()

	cases := []struct {
		name       string
		code       int
		message    string
		wantStatus int
		wantBody   []string
	}{
		{"copyright refusal", 23018, "download file size limit", http.StatusForbidden, []string{"download unavailable", "23018", "文件不支持下载"}},
		{"gone", 14013, "file not found", http.StatusNotFound, []string{"download not found"}},
		{"rate limited", 429, "too many requests", http.StatusTooManyRequests, []string{"download rate limited"}},
		{"upstream failure", 500, "boom", http.StatusBadGateway, []string{"download failed"}},
	}
	for _, tc := range cases {
		logs.Reset()
		e.mock.SetDownloadFailure(tc.code, tc.message)
		req := e.req(t, http.MethodGet, "/movie.mp4", nil, false)
		req.Header.Set("Range", "bytes=0-9")
		resp, body := doRaw(t, c, req)
		if resp.StatusCode != tc.wantStatus {
			t.Fatalf("%s: redirect GET = %d %q, want %d", tc.name, resp.StatusCode, body, tc.wantStatus)
		}
		if resp.Header.Get("Location") != "" {
			t.Fatalf("%s: failed redirect exposed Location %q", tc.name, resp.Header.Get("Location"))
		}
		if resp.Header.Get("Content-Range") != "" {
			t.Fatalf("%s: error response kept stale Content-Range %q", tc.name, resp.Header.Get("Content-Range"))
		}
		for _, want := range tc.wantBody {
			if !strings.Contains(string(body), want) {
				t.Fatalf("%s: error body %q missing %q", tc.name, body, want)
			}
		}
		logText := logs.String()
		for _, want := range []string{"[dav] error GET /movie.mp4", "-> " + strconv.Itoa(tc.wantStatus)} {
			if !strings.Contains(logText, want) {
				t.Fatalf("%s: error log missing %q:\n%s", tc.name, want, logText)
			}
		}
		if strings.Contains(logText, "/cdn/") || strings.Contains(logText, "http://") {
			t.Fatalf("%s: error log leaked a URL:\n%s", tc.name, logText)
		}
	}

	logs.Reset()
	e.mock.SetDownloadFailure(23018, "download file size limit")
	resp, body := doRaw(t, c, e.req(t, http.MethodHead, "/movie.mp4", nil, false))
	if resp.StatusCode != http.StatusForbidden || len(body) != 0 || resp.Header.Get("Location") != "" {
		t.Fatalf("HEAD failure in redirect mode = %d body=%q Location=%q, want 403 empty without Location", resp.StatusCode, body, resp.Header.Get("Location"))
	}
	if !strings.Contains(logs.String(), "[dav] error HEAD /movie.mp4") || !strings.Contains(logs.String(), "-> 403") {
		t.Fatalf("HEAD failure log incomplete:\n%s", logs.String())
	}
	if got := e.mock.CDNGetCount(); got != 0 {
		t.Fatalf("CDN requests while /file/download was failing = %d, want 0", got)
	}
}

func TestRelayModeStreamsThroughServer(t *testing.T) {
	e, logs := newDownloadModeEnv(t, dav.DownloadRelay, false)
	data := patternBytes(1500)
	e.mock.CreateFile("0", "file.bin", data)
	e.client.InvalidateCache()
	c := noRedirectClient()

	req := e.req(t, http.MethodGet, "/file.bin", nil, false)
	req.Header.Set("Range", "bytes=100-199")
	resp, body := doRaw(t, c, req)
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("relay GET = %d %q, want 206", resp.StatusCode, body)
	}
	if resp.Header.Get("Location") != "" {
		t.Fatalf("relay mode unexpectedly returned Location %q", resp.Header.Get("Location"))
	}
	if !bytes.Equal(body, data[100:200]) {
		t.Fatalf("relay body mismatch: got %d bytes", len(body))
	}
	if e.mock.CDNGetCount() == 0 {
		t.Fatal("relay mode did not fetch the body from the CDN")
	}
	if !strings.Contains(logs.String(), "-> 206") {
		t.Fatalf("relay access log missing 206:\n%s", logs.String())
	}
}

func TestRedirectModeKeepsCopyRelaying(t *testing.T) {
	e, _ := newDownloadModeEnv(t, dav.DownloadRedirect, false)
	data := patternBytes(3000)
	e.mock.CreateFile("0", "src.bin", data)
	e.client.InvalidateCache()
	c := noRedirectClient()

	req := e.req(t, "COPY", "/src.bin", nil, false)
	req.Header.Set("Destination", e.url("/dst.bin"))
	resp, body := doRaw(t, c, req)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("COPY in redirect mode = %d %q, want 201", resp.StatusCode, body)
	}
	if resp.Header.Get("Location") != "" {
		t.Fatalf("COPY in redirect mode unexpectedly returned Location %q", resp.Header.Get("Location"))
	}
	n, ok := e.mock.FindByPath("/dst.bin")
	if !ok || !bytes.Equal(n.Data, data) {
		t.Fatalf("copied file missing or content mismatch: ok=%v len=%d", ok, len(n.Data))
	}
	if e.mock.CDNGetCount() == 0 {
		t.Fatal("COPY did not read the source through the relay path")
	}
}
