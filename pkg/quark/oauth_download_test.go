package quark

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestOAuthDownloadExpiry(t *testing.T) {
	c := NewClient(nil, Options{OAuth: &OAuthSession{AccessToken: "token", UserID: "user", DeviceID: "device"}})
	defer c.Close()
	now := time.Unix(1_800_000_000, 0)
	for query, want := range map[string]bool{
		"auth_key=1800000301-sig": false,
		"auth_key=1800000300-sig": true,
		"expires=1800000300":      true,
		"Expires=1800000301":      false,
	} {
		if c.downloadURLExpiring("https://dl.drive.quark.cn/movie?"+query, now) != want {
			t.Errorf("unexpected OAuth download expiry for %s", query)
		}
	}
}

func TestOAuthDownloadRelay(t *testing.T) {
	const token = "fixture-token"
	var signs, cdn, redirects int
	tr := downloadTransport(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/open/v1/file/get_download_url":
			signs++
			var payload map[string]string
			if req.Method != http.MethodPost || req.URL.Query().Get("access_token") != token || req.Header.Get("Cookie") != "" {
				t.Fatal("expected Open API authentication without desktop cookies")
			}
			if err := json.NewDecoder(req.Body).Decode(&payload); err != nil || len(payload) != 1 || payload["fid"] != "movie" {
				t.Fatalf("unexpected download request body: %v, %v", payload, err)
			}
			const data = `{"status":0,"errno":0,"data":{"download_url":"https://dl.drive.quark.cn/movie?sig=signed","size":"6"}}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
		case "/movie":
			cdn++
			if req.Header.Get("X-Agent-ID") != oauthAgentID || req.Header.Get("Cache-Control") != "" {
				t.Fatal("expected Skill headers on the Quark CDN request")
			}
			if req.Method != http.MethodGet || req.Header.Get("Range") != "bytes=2-5" {
				t.Fatal("expected a ranged download")
			}
			id, err := req.Cookie("x_pan_client_id")
			if err != nil || id.Value != "third_party_agent" {
				t.Fatal("missing client ID on Quark CDN")
			}
			auth, err := req.Cookie("x_pan_access_token")
			if err != nil || auth.Value != token || len(req.Cookies()) != 2 {
				t.Fatal("unexpected credentials on Quark CDN")
			}
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://quark.cn.example/redirect"}}}, nil
		case "/redirect":
			redirects++
			if req.Header.Get("Cookie") != "" || req.Header.Get("Authorization") != "" || req.Header.Get("X-Agent-ID") != "" || strings.Contains(req.URL.String(), token) {
				t.Fatal("OAuth credentials leaked to a third-party host")
			}
			return partial("2-5/6", "cdef"), nil
		default:
			t.Fatalf("unexpected request path %s", req.URL.Path)
			return nil, errors.New("unexpected request")
		}
	})
	c := NewClient(NewCookieStore("legacy=unused"), Options{
		OAuth:     &OAuthSession{AccessToken: token, UserID: "user", DeviceID: "device"},
		Transport: tr,
	})
	defer c.Close()
	ctx := context.Background()
	if err := c.PrepareDownload(ctx, "movie"); err != nil {
		t.Fatal(err)
	}
	if u, err := c.ResolveDownloadURL(ctx, "movie"); u != "" || !errors.Is(err, ErrOAuthUnsupported) {
		t.Fatal("OAuth session exposed a redirect URL")
	}
	r, err := c.OpenReader(ctx, "movie", 6)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Seek(2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err != nil || string(data) != "cdef" || signs != 1 || cdn != 1 || redirects != 1 {
		t.Fatalf("relay = %q, %v, requests = %d/%d/%d", data, err, signs, cdn, redirects)
	}
}

func TestOAuthDownloadSizeLimitClassification(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		limited    bool
	}{
		{"size", `{"status":-1,"errno":23018,"error_info":"download file size limit[PRIVATE]"}`, true},
		{"unspecified", `{"status":-1,"errno":23018}`, false},
		{"other", `{"status":-1,"errno":23018,"error_info":"other refusal [PRIVATE]"}`, false},
		{"copyright", `{"status":-1,"errno":41060,"error_info":"download file size limit[PRIVATE]"}`, false},
		{"object", `{"status":-1,"errno":23018,"error_info":{"detail":"PRIVATE"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := NewOAuthClient(Options{
				OAuth: &OAuthSession{AccessToken: "PRIVATE", UserID: "user", DeviceID: "device"},
				Transport: downloadTransport(func(r *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				}),
			})
			defer c.Close()
			err := c.PrepareDownload(context.Background(), "movie")
			var api *APIError
			if !errors.As(err, &api) || api.HTTPStatus != http.StatusBadRequest || !errors.Is(err, ErrDownloadUnsupported) ||
				errors.Is(err, ErrOAuthDownloadSizeLimit) != tc.limited || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatalf("unexpected OAuth download error: %v", err)
			}
			if strings.Contains(err.Error(), "Cookie") != tc.limited {
				t.Fatal("Cookie guidance must be specific to size refusals")
			}
		})
	}
}

func TestOAuthDownloadRejectsUnsafeURL(t *testing.T) {
	c := NewClient(nil, Options{
		OAuth: &OAuthSession{AccessToken: "token", UserID: "user", DeviceID: "device"},
		Transport: downloadTransport(func(req *http.Request) (*http.Response, error) {
			const data = `{"status":0,"errno":0,"data":{"download_url":"http://dl.drive.quark.cn/movie?sig=PRIVATE"}}`
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data))}, nil
		}),
	})
	defer c.Close()
	if err := c.PrepareDownload(context.Background(), "movie"); err == nil || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("insecure OAuth download URL accepted or leaked")
	}
}
