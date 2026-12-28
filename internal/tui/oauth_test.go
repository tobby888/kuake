package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

func oauthFixture(t *testing.T) *model {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"APPDATA", "HOME", "XDG_CONFIG_HOME"} {
		t.Setenv(name, dir)
	}
	m, _ := mouseFixture(t)
	m.openBrowser = func(string) error { return errors.New("test browser unavailable") }
	return m
}

func TestOAuthBrowserFallbackAndCancellation(t *testing.T) {
	m := oauthFixture(t)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 15})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/agent/v1/get_authorize_page_url":
			fmt.Fprint(w, `{"status":0,"data":{"authorize_page_url":"https://open-api-drive.quark.cn/open/v1/oauth/agent?ticket=private","page_code":"page","device_id":"device"}}`)
		case "/agent/v1/oauth/get_aac_by_pagecode":
			fmt.Fprint(w, `{"status":0,"data":{"status":"pending"}}`)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	m.options.OpenBaseURL = s.URL
	opens := 0
	copied := ""
	m.copyText = func(s string) error { copied = s; return nil }
	m.openBrowser = func(url string) error {
		opens++
		if !strings.Contains(url, "ticket=private") {
			t.Error("missing authorization URL")
		}
		return errors.New("browser failed on " + url)
	}
	pending := clickLabel(t, m, "官方 OAuth 登录")
	if pending == nil || m.auth == nil {
		t.Fatal("OAuth option did not start authorization")
	}
	_, wait := m.Update(pending())
	if opens != 1 || !m.failed || strings.Contains(m.View(), "private") {
		t.Fatal("failed to open the authorization page safely")
	}
	clickLabel(t, m, "重新打开浏览器")
	if opens != 2 || copied != "" {
		t.Fatal("missing browser fallback actions")
	}
	drive(m, clickLabel(t, m, "复制授权链接"))
	if copied != m.auth.authURL || strings.Contains(m.View(), "private") {
		t.Fatal("clipboard fallback changed or displayed the authorization URL")
	}
	clickLabel(t, m, "输入授权码")
	press(m, "private-code")
	if m.auth != nil || m.field != oauthCode || strings.Contains(m.View(), "private") {
		t.Fatal("manual fallback left browser login running or displayed the code")
	}
	m.Update(wait())
	if m.field != oauthCode || m.client != nil {
		t.Fatal("stale browser result interrupted the manual login")
	}
	clickLabel(t, m, "取消")
	if m.input.Value() != "" || m.field != noField {
		t.Fatal("canceled code was not cleared")
	}
	pending = press(m, "o")
	press(m, "esc")
	m.Update(pending())
	if opens != 2 || m.auth != nil || m.client != nil {
		t.Fatal("canceled OAuth flow reopened the browser or replaced the session")
	}
}

func TestOAuthManualLoginAndReload(t *testing.T) {
	m := oauthFixture(t)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("cookie reached the OAuth API")
		}
		switch r.URL.Path {
		case "/agent/v1/get_authorize_page_url":
			fmt.Fprint(w, `{"status":0,"data":{"authorize_page_url":"https://open-api-drive.quark.cn/open/v1/oauth/agent?ticket=private","page_code":"page","device_id":"device"}}`)
		case "/agent/v1/oauth/get_aac_by_pagecode":
			fmt.Fprint(w, `{"status":0,"data":{"status":"success","agent_auth_code":"already-confirmed"}}`)
		case "/agent/v1/oauth/agent_auth_code":
			switch r.URL.Query().Get("agent_auth_code") {
			case "already-confirmed":
				fmt.Fprint(w, `{"status":0,"data":{"status":"second_confirmed","user_id":"user","device_id":"device"}}`)
			case "private-code":
				fmt.Fprint(w, `{"status":0,"data":{"status":"confirmed","access_token":"private-access","refresh_token":"private-refresh","user_id":"user","device_id":"device"}}`)
			default:
				t.Error("unexpected authorization code")
			}
		case "/open/v1/user/info":
			fmt.Fprint(w, `{"status":0,"data":{"user_id":"user","nickname":"测试账号"}}`)
		case "/open/v1/file/list":
			w.Header().Set("X-New-Access-Token", "private-rotated")
			fmt.Fprint(w, `{"status":0,"data":{"last_page":true,"file_list":[{"fid":"test","filename":"已授权.txt","file_type":"1"}]}}`)
		default:
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	m.options.OpenBaseURL = s.URL
	press(m, "m")
	press(m, "enter")
	if m.auth != nil || !m.failed {
		t.Fatal("empty code started a browser login")
	}
	t.Setenv("QUARK_COOKIE", "__pus=unrelated")
	press(m, "m")
	press(m, " https://example.invalid/callback?code=private-code ")
	drive(m, press(m, "enter"))
	for i := 0; i < 3; i++ {
		if m.client == nil || !m.client.IsOAuth() || m.page != files || !m.browser.loaded ||
			m.input.Value() != "" || !strings.Contains(m.View(), "已授权.txt") || strings.Contains(m.View(), "private") {
			t.Fatalf("OAuth login or reload %d failed, notice=%q", i, m.notice)
		}
		saved, err := quark.LoadSession(m.session)
		if err != nil || saved.OAuth == nil || saved.OAuth.AccessToken != "private-rotated" ||
			saved.Cookie != "" || saved.Nickname != "测试账号" {
			t.Fatal("OAuth session not saved as an independent session")
		}
		press(m, "1")
		if !strings.Contains(m.View(), "官方 OAuth ·") {
			t.Fatal("missing OAuth account status")
		}
		switch i {
		case 0:
			t.Setenv("QUARK_COOKIE", "")
			drive(m, press(m, "r"))
		case 1:
			m.openBrowser = func(string) error { return nil }
			drive(m, press(m, "o"))
		}
	}
	oldClient := m.client
	m.links = linkState{task: linkShareReady, shareToken: &quark.ShareToken{SToken: "private"}}
	press(m, "c")
	press(m, "__pus=pus-ticket-test-123; __puus=puus-ticket-test-123")
	drive(m, press(m, "enter"))
	saved, err := quark.LoadSession(m.session)
	if err != nil || saved.OAuth != nil || saved.Cookie == "" || m.client.IsOAuth() || !strings.Contains(m.View(), "Cookie") {
		t.Fatal("switching to Cookie retained OAuth credentials")
	}
	if m.links.task != linkIdle || m.links.shareToken != nil {
		t.Fatal("old share preview retained after channel switch")
	}
	m.links.task = linkShareLoading
	m.Update(shareLookupMsg{client: oldClient, token: &quark.ShareToken{SToken: "private"}})
	if m.links.task != linkShareLoading || m.links.shareToken != nil {
		t.Fatal("stale OAuth result overwrote current Cookie operation")
	}
}

func TestOAuthErrorsAndAccountGuard(t *testing.T) {
	m, _ := mouseFixture(t)
	m.browser.loading = &listing{}
	for _, key := range []string{"o", "m"} {
		if press(m, key) != nil || m.auth != nil || m.field != noField || !m.failed {
			t.Fatal("account switch allowed during directory loading")
		}
	}
	m.browser.loading = nil
	for _, err := range []error{context.DeadlineExceeded, quark.ErrOAuthDenied, quark.ErrOAuthCode, quark.ErrOAuthPrevious} {
		m.auth = &login{authURL: "private", cancel: func() {}}
		m.Update(authMsg{login: m.auth, err: fmt.Errorf("private: %w", err)})
		if !m.failed || m.auth != nil || !strings.Contains(m.notice, "授权") || strings.Contains(m.View(), "private") {
			t.Fatal("failed to report OAuth failure safely")
		}
	}
}

func TestOAuthRequiresCookieForMagnets(t *testing.T) {
	m, _ := mouseFixture(t)
	m.client = quark.NewClient(nil, quark.Options{OAuth: &quark.OAuthSession{
		AccessToken: "private-access", UserID: "user", DeviceID: "device",
	}})
	defer m.client.Close()
	press(m, "5")
	if !strings.Contains(m.View(), "转存分享链接") || !strings.Contains(m.View(), "导入 Cookie") {
		t.Fatal("OAuth links view should distinguish share links and magnet links")
	}
	if cmd := press(m, "m"); cmd != nil || m.field != noField || !m.failed || !strings.Contains(m.notice, "Cookie") {
		t.Fatal("OAuth magnet shortcut did not prompt for Cookie login")
	}
	_, cmd := m.Update(linkClipboardMsg{client: m.client, text: testMagnet})
	if cmd != nil || m.links.magnet != "" || m.links.cancel != nil || !m.failed || !strings.Contains(m.notice, "Cookie") {
		t.Fatal("clipboard magnet bypassed the Cookie prompt")
	}
	clickLabel(t, m, "前往账号页")
	clickLabel(t, m, "导入 Cookie")
	if m.page != account || m.field != cookie {
		t.Fatal("failed to reach Cookie login from the unsupported operation")
	}
}

func TestOAuthVideoSizeLimitLoginChoice(t *testing.T) {
	m := oauthFixture(t)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 15})
	m.client = quark.NewOAuthClient(quark.Options{OAuth: &quark.OAuthSession{
		AccessToken: "private-access", UserID: "user", DeviceID: "device",
	}})
	defer m.client.Close()
	m.page = files
	item := quark.FileItem{FID: "movie", FileName: "movie.mp4"}
	m.browser = browser{loaded: true, items: []quark.FileItem{item}}
	s := &server{Server: &http.Server{}}
	m.server = s
	fail := func(err error) {
		t.Helper()
		m.buffer = &videoBuffer{server: s, item: item, player: m.player, cancel: func() {}}
		if _, launch := m.Update(bufferReady{m.buffer, err}); launch != nil || m.buffer != nil {
			t.Fatal("failed prebuffer launched a player or stayed active")
		}
	}
	fail(&quark.APIError{Code: 41060})
	if m.oauthSizeLimit || !m.failed {
		t.Fatal("unrelated refusal offered a channel switch")
	}
	fail(fmt.Errorf("private: %w", quark.ErrOAuthDownloadSizeLimit))
	view := m.View()
	for _, want := range []string{"23018", "大小", "停止 WebDAV", "导入 Cookie", "扫码登录", "继续使用 OAuth"} {
		if !strings.Contains(view, want) {
			t.Fatalf("missing %q on narrow display: %s", want, view)
		}
	}
	press(m, "enter")
	clickLabel(t, m, "继续使用 OAuth")
	if m.oauthSizeLimit || !m.client.IsOAuth() || m.server != s || s.stopped || strings.Contains(view, "private") {
		t.Fatal("dismissing the prompt changed the active session or service, or leaked details")
	}
	fail(quark.ErrOAuthDownloadSizeLimit)
	clickLabel(t, m, "导入 Cookie")
	if m.page != account || m.field != cookie || m.server != nil || !s.stopped || !m.client.IsOAuth() {
		t.Fatal("explicit switch should stop WebDAV and wait for a validated Cookie")
	}
	press(m, "esc")
	if !m.client.IsOAuth() {
		t.Fatal("canceling Cookie input replaced the OAuth session")
	}
}

func TestOAuthDownloadSizeLimitDuringEdit(t *testing.T) {
	m := oauthFixture(t)
	m.client = quark.NewOAuthClient(quark.Options{OAuth: &quark.OAuthSession{
		AccessToken: "private-access", UserID: "user", DeviceID: "device",
	}})
	defer func() { m.client.Close() }()
	m.page = files
	m.edit(search, "test")
	m.job = &transfer{}
	m.Update(doneMsg{m.job, quark.ErrOAuthDownloadSizeLimit})
	if m.oauthSizeLimit || m.field != search || !strings.Contains(m.notice, "Cookie") {
		t.Fatal("a background download should only show a notice during editing")
	}
	press(m, "esc")
	m.job = &transfer{}
	m.Update(doneMsg{m.job, quark.ErrOAuthDownloadSizeLimit})
	if !m.oauthSizeLimit || strings.Contains(m.View(), "停止 WebDAV") {
		t.Fatal("expected a login choice without a WebDAV shutdown warning")
	}
	drive(m, press(m, "s"))
	if m.client == nil || m.client.IsOAuth() || m.page != files || m.oauthSizeLimit {
		t.Fatal("scan did not switch from OAuth to the Cookie session")
	}
}
