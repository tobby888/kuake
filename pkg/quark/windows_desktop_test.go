package quark

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestWindowsDesktopRendererEnvelopeAndDriveDefaults fixes the Windows
// 7.7.5.1119 renderer profile observed in an isolated official guest profile.
// The local httptest server is plain HTTP, so NewClient skips the production
// Chromium transport, while the renderer header/query branches still run.
func TestWindowsDesktopRendererEnvelopeAndDriveDefaults(t *testing.T) {
	var gotHeaders http.Header
	var gotRawQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/1/clouddrive/file/sort" {
			http.NotFound(w, r)
			return
		}
		gotHeaders = r.Header.Clone()
		gotRawQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":200,"code":0,"data":{"list":[]}}`))
	}))
	defer srv.Close()

	c := NewClient(NewCookieStore("__kuus=k; __uus=u"), Options{
		Platform:      PlatformWindowsDesktop,
		DeviceModel:   "TestPC",
		DriveBaseURL:  srv.URL,
		AuthBaseURL:   srv.URL,
		PanBaseURL:    srv.URL,
		AllowInsecure: true,
		Transport:     http.DefaultTransport,
		NativeAuth:    &NativeAuth{KPS: "win-kps", Sign: "win-sign", VCode: "win-vcode"},
	})
	if err := c.ValidateSession(context.Background()); err != nil {
		t.Fatalf("ValidateSession with Windows profile: %v", err)
	}

	if got := gotHeaders.Get("User-Agent"); got != DefaultWindowsDesktopUserAgent {
		t.Errorf("User-Agent = %q", got)
	}
	for key, want := range map[string]string{
		"Accept-Language":    "zh-CN,zh;q=0.9",
		"Sec-Ch-Ua":          `"Not(A:Brand";v="8", "Chromium";v="144"`,
		"Sec-Ch-Ua-Mobile":   "?0",
		"Sec-Ch-Ua-Platform": `"Windows"`,
		"Sec-Fetch-Site":     "same-site",
		"Sec-Fetch-Mode":     "cors",
		"Sec-Fetch-Dest":     "empty",
		"Accept-Encoding":    macAcceptEncoding,
		"Priority":           macPriority,
		"X-U-Kps-Wg":         "win-kps",
		"X-U-Sign-Wg":        "win-sign",
		"X-U-Vcode":          "win-vcode",
	} {
		if got := gotHeaders.Get(key); got != want {
			t.Errorf("Windows renderer header %s = %q, want %q", key, got, want)
		}
	}
	for _, forbidden := range []string{"Origin", "Referer"} {
		if got := gotHeaders.Get(forbidden); got != "" {
			t.Errorf("Windows renderer request unexpectedly sent %s=%q", forbidden, got)
		}
	}
	if got := gotHeaders.Get("Cookie"); got != "__kuus=k; __uus=u" {
		t.Errorf("Cookie = %q", got)
	}
	if strings.Contains(gotRawQuery, "%3A") || strings.Contains(gotRawQuery, "%2C") {
		t.Errorf("Windows axios encoding was double-escaped: %s", gotRawQuery)
	}
	if !strings.Contains(gotRawQuery, "_sort=file_type:asc,updated_at:desc") {
		t.Errorf("Windows raw axios sort missing: %s", gotRawQuery)
	}
	if got := gotHeaders.Get("X-Quarkdav-Bridge-Cookie-Changed"); got != "" {
		t.Errorf("plain Go transport received bridge-only header %q", got)
	}
	q, err := url.ParseQuery(gotRawQuery)
	if err != nil {
		t.Fatalf("parse Windows sort query: %v", err)
	}
	for key, want := range map[string]string{
		"pr": "ucpro", "fr": "win", "sys": "win32", "ve": "7.7.5.1119",
		"uc_param_str": macOSUCorParamString, "device_model": "TestPC",
		"_sort": "file_type:asc,updated_at:desc",
		"_page": "1", "_size": "100", "_fetch_total": "1", "_fetch_sub_dirs": "0",
		"kkkk": "1", "fetch_all_file": "1", "fetch_risk_file_name": "1", "last_view_file_size": "1",
	} {
		if got := q.Get(key); got != want {
			t.Errorf("Windows sort query %s = %q, want %q", key, got, want)
		}
	}
	if !q.Has("cat") || q.Get("cat") != "" {
		t.Errorf("Windows sort query missing empty cat: %s", gotRawQuery)
	}
}
