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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func oauthTestClient(t *testing.T, auth *OAuthSession, serve http.HandlerFunc) *Client {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{"APPDATA", "XDG_CONFIG_HOME", "HOME"} {
		t.Setenv(key, dir)
	}
	srv := httptest.NewServer(serve)
	t.Cleanup(srv.Close)
	c := NewOAuthClient(Options{OpenBaseURL: srv.URL, DriveBaseURL: srv.URL, AllowInsecure: true, OAuth: auth})
	t.Cleanup(c.Close)
	return c
}

func TestOAuthBrowserLoginAndSession(t *testing.T) {
	var polls atomic.Int32
	c := oauthTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("req_id") == "" || r.Header.Get("X-Pan-Client-ID") != oauthClientID || len(r.Header.Get("X-Pan-Token")) != 64 ||
			r.Header.Get("X-Agent-ID") != oauthAgentID || r.Header.Get("Cookie") != "" {
			t.Error("invalid skill request headers")
		}
		if r.URL.Path != oauthUserInfoPath && (q.Has("access_token") || r.Header.Get("Authorization") != "") {
			t.Error("login inherited another account")
		}
		switch r.URL.Path {
		case "/agent/v1/get_authorize_page_url":
			var params map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&params) != nil || params["client_id"] != oauthClientID ||
				params["agent_id"] != oauthAgentID || params["client_device_id"] == "" {
				t.Error("invalid page request")
			}
			fmt.Fprint(w, `{"status":0,"data":{"authorize_page_url":"https://pan.quark.cn/open/v1/oauth/agent?flow=page-key#/bind","page_code":"page-secret","device_id":"device"}}`)
		case oauthPollPath:
			if r.Method != "GET" || q.Get("page_code") != "page-secret" {
				t.Error("missing page code")
			}
			switch polls.Add(1) {
			case 1:
				fmt.Fprint(w, `{"status":0,"data":null}`)
			case 2:
				fmt.Fprint(w, `{"status":0,"data":{"status":"pending"}}`)
			default:
				fmt.Fprint(w, `{"status":0,"data":{"status":"success","agent_auth_code":"single-use"}}`)
			}
		case "/agent/v1/oauth/agent_auth_code":
			if q.Get("agent_auth_code") != "single-use" || q.Get("client_device_id") != oauthDeviceID() {
				t.Error("invalid code exchange")
			}
			fmt.Fprint(w, `{"status":0,"data":{"status":"confirmed","user_id":42,"access_token":"token","refresh_token":"refresh"}}`)
		case oauthUserInfoPath:
			if q.Has("access_token") || q.Get("device_id") != "device" || r.Header.Get("Authorization") != "Bearer token" {
				t.Error("invalid account validation")
			}
			w.Header().Set("X-New-Access-Token", "rotated")
			fmt.Fprint(w, `{"status":0,"data":{"user_id":"42","nickname":"tester"}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var opened bool
	account, err := c.LoginWithOAuth(ctx, OAuthHooks{PollInterval: time.Millisecond, OnURL: func(raw string) error {
		opened = true
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal("bad browser URL")
		}
		q := u.Query()
		if u.Fragment != "/bind" || q.Get("flow") != "page-key" || !q.Has("redirect_uri") || q.Get("scope") != "clouddrive.base clouddrive.netdisk" ||
			q.Get("device_id") != "device" || q.Get("client_device_id") != oauthDeviceID() || q.Has("page_code") {
			t.Error("bad browser parameters")
		}
		return nil
	}})
	if err != nil || !opened || polls.Load() != 3 || account.UserID != "42" || account.Nickname != "tester" || !c.IsOAuth() {
		t.Fatalf("OAuth login failed: %v", err)
	}
	file := filepath.Join(t.TempDir(), "session.json")
	if err := c.SaveSession(file, account.Nickname); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSession(file)
	if err != nil || s.Cookie != "" || s.NativeAuth != nil || s.OAuth == nil ||
		*s.OAuth != (OAuthSession{AccessToken: "rotated", RefreshToken: "refresh", DeviceID: "device", UserID: "42"}) {
		t.Fatal("incomplete OAuth session")
	}
	b, _ := os.ReadFile(file)
	for _, substr := range []string{"page-secret", "single-use", "page-key", "cookie"} {
		if strings.Contains(string(b), substr) {
			t.Error("persisted temporary or unrelated credentials")
		}
	}
}

func TestOAuthManualCodeAndSecondConfirmation(t *testing.T) {
	for _, tc := range []struct {
		status, prior, user string
		want                error
	}{
		{"second_confirmed", "42", "42", nil},
		{"second_confirmed", "different", "42", ErrOAuthPrevious},
		{"install_confirmed", "", "42", nil},
		{"expired", "", "42", ErrOAuthCode},
		{"denied", "", "42", ErrOAuthDenied},
		{"confirmed", "", "different", ErrAuthExpired},
	} {
		t.Run(tc.status+"-"+tc.prior+tc.user, func(t *testing.T) {
			c := oauthTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/agent/v1/oauth/agent_auth_code":
					if r.URL.Query().Get("agent_auth_code") != "a+b" {
						t.Error("wrong manual code")
					}
					fmt.Fprintf(w, `{"status":0,"data":{"status":%q,"user_id":"42","access_token":"grant","refresh_token":"new","device_id":"dev"}}`, tc.status)
				case oauthUserInfoPath:
					expected := "grant"
					if tc.status == "second_confirmed" {
						expected = "previous"
					}
					if r.Header.Get("Authorization") != "Bearer "+expected {
						t.Error("incorrect account token")
					}
					fmt.Fprintf(w, `{"status":0,"data":{"user_id":%q}}`, tc.user)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			})
			previous := &OAuthSession{UserID: tc.prior, DeviceID: "dev", AccessToken: "previous", RefreshToken: "old"}
			_, err := c.LoginWithOAuth(context.Background(), OAuthHooks{Code: "https://pan.quark.cn/callback?code=a%2Bb", Previous: previous})
			if !errors.Is(err, tc.want) || c.IsOAuth() != (tc.want == nil) {
				t.Fatalf("invalid result %v", err)
			}
			if c.IsOAuth() && c.oauth.snapshot().RefreshToken != "new" {
				t.Fatal("lost new refresh credential")
			}
		})
	}
}

func TestOAuthRotationAndNoDesktopFallback(t *testing.T) {
	var rotations, changes atomic.Int32
	c := oauthTestClient(t, &OAuthSession{AccessToken: "old", RefreshToken: "prior", UserID: "user", DeviceID: "device"}, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case oauthUserInfoPath:
			switch r.Header.Get("Authorization") {
			case "Bearer old":
				fmt.Fprint(w, `{"status":-1,"errno":11001}`)
			case "Bearer new":
				fmt.Fprint(w, `{"status":0,"data":{"user_id":"user"}}`)
			default:
				t.Error("unexpected account credential")
			}
		case oauthRotatePath:
			var params map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&params) != nil || params["refresh_token"] != "prior" || params["device_id"] != "device" || r.URL.Query().Has("refresh_token") {
				t.Error("incorrect rotation request")
			}
			rotations.Add(1)
			fmt.Fprint(w, `{"status":0,"data":{"access_token":"new","refresh_token":"next"}}`)
		default:
			t.Errorf("unexpected desktop operation %s", r.URL.Path)
		}
	})
	path := filepath.Join(t.TempDir(), "session.json")
	c.SetSessionOnChange(func() {
		changes.Add(1)
		if err := c.SaveSession(path, "test"); err != nil {
			t.Error(err)
		}
	})
	var wg sync.WaitGroup
	ctx := context.Background()
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.ValidateSession(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	c.oauth.rotate("old", "stale", "")
	s, err := LoadSession(path)
	if err != nil || changes.Load() != 1 || rotations.Load() != 1 || s.OAuth == nil || s.OAuth.RefreshToken != "next" || s.OAuth.AccessToken != "new" {
		t.Fatal("credential rotation was not serialized and saved")
	}
	if _, err := c.ParseOfflineMagnet(ctx, "magnet:?xt=urn:btih:test", ""); !errors.Is(err, ErrOAuthUnsupported) {
		t.Error("magnet should require Cookie")
	}
	if _, err := c.doJSON(ctx, "GET", "/1/clouddrive/task", nil, nil); !errors.Is(err, ErrOAuthUnsupported) {
		t.Error("desktop request was not blocked")
	}
}

func TestOAuthCredentialIsolationAndErrors(t *testing.T) {
	for _, raw := range []string{"http://pan.quark.cn/", "https://quark.cn.other.test/", "https://user@pan.quark.cn/", "file:///secret", "https://pan.quark.cn:8080/"} {
		if _, err := authorizationURL(raw); err == nil {
			t.Error("untrusted browser URL accepted")
		}
	}
	path := filepath.Join(t.TempDir(), "session.json")
	for _, raw := range []string{
		`{"oauth":{"access_token":"invalid;extra","device_id":"dev","user_id":"u"}}`,
		`{"oauth":{"access_token":"test","device_id":"dev","user_id":"u"},"cookie":"a=b"}`,
		`{"oauth":{"access_token":"test","user_id":"u"}}`,
	} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSession(path); err == nil {
			t.Error("invalid session accepted")
		}
	}
	c := oauthTestClient(t, nil, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"status":-1,"errno":11000,"error_info":"secret-code","agent_msg":"secret-code"}`)
	})
	_, err := c.LoginWithOAuth(context.Background(), OAuthHooks{Code: "secret-code"})
	if !errors.Is(err, ErrAuthExpired) || strings.Contains(err.Error(), "secret-code") || c.IsOAuth() {
		t.Fatal("login failure leaked credentials or activated session")
	}
}
