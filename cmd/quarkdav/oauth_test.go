package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kuake/quarkdav/pkg/quark"
)

type oauthTransport func(*http.Request) (*http.Response, error)

func (f oauthTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOAuthCLI(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{"APPDATA", "HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(key, dir)
	}
	path := filepath.Join(dir, "oauth.json")
	t.Setenv("QUARK_COOKIE", "temp=override")
	t.Setenv("QUARKDAV_QR_MODE", "ignore")
	prev := http.DefaultTransport
	http.DefaultTransport = oauthTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Cookie") != "" || r.URL.Host != "open-api-drive.quark.cn" {
			t.Fatal("OAuth used the Cookie transport")
		}
		var response string
		header := make(http.Header)
		switch r.URL.Path {
		case "/agent/v1/oauth/agent_auth_code":
			if r.URL.Query().Get("agent_auth_code") != "test-code" {
				t.Fatal("incorrect manual code")
			}
			response = `{"status":0,"data":{"status":"confirmed","user_id":"u","device_id":"dev","access_token":"first"}}`
		case "/open/v1/user/info":
			if r.Header.Get("Authorization") == "Bearer first" {
				header.Set("X-New-Access-Token", "next")
			} else if r.Header.Get("Authorization") == "Bearer next" {
				header.Set("X-New-Access-Token", "final")
			} else {
				t.Fatal("incorrect access credential")
			}
			response = `{"status":0,"data":{"user_id":"u","nickname":"demo"}}`
		default:
			t.Fatalf("unexpected endpoint %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	defer func() { http.DefaultTransport = prev }()
	in, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err = out.WriteString("test-code\n"); err != nil {
		t.Fatal(err)
	}
	_ = out.Close()
	original := os.Stdin
	os.Stdin = in
	defer func() { os.Stdin = original }()
	if err := runLogin([]string{"--oauth-code", "--session", path}); err != nil {
		t.Fatal(err)
	}
	c, _, env, err := loadClient(path, quark.Options{})
	if err != nil || !env || c.IsOAuth() || c.Store().Header() != "temp=override" {
		t.Fatal("environment override did not stay separate")
	}
	c.Close()
	t.Setenv("QUARK_COOKIE", "")
	if err := runWhoAmI([]string{"--session", path}); err != nil {
		t.Fatal(err)
	}
	s, err := quark.LoadSession(path)
	if err != nil || s.OAuth == nil || s.OAuth.AccessToken != "final" || s.Cookie != "" || s.Nickname != "demo" {
		t.Fatal("saved grant was not refreshed")
	}
	err = runServe([]string{"--session", path, "--addr", "192.168.1.5:8080", "--user", "user", "--password", "pw", "--download-mode", "302"})
	if err == nil || !strings.Contains(err.Error(), "Cookie") || !strings.Contains(err.Error(), "relay") {
		t.Fatalf("missing redirect guidance: %v", err)
	}
}

func TestOAuthCLIRejectsConflictingModes(t *testing.T) {
	d := t.TempDir()
	for _, key := range []string{"APPDATA", "HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(key, d)
	}
	for _, args := range [][]string{
		{"--oauth", "--cookie", "private-value"},
		{"--oauth", "--qr-mode", "native"},
		{"--oauth", "--qr-out", "test.png"},
		{"--oauth", "--oauth-code"},
		{"--no-browser"},
		{"--oauth-code=private-value"},
		{"--oauth-code", "private-value"},
	} {
		if err := runLogin(args); err == nil || strings.Contains(err.Error(), "private-value") {
			t.Fatal("invalid mode accepted or echoed credentials")
		}
	}
}
