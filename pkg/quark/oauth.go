package quark

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// OAuthHooks controls browser integration. Code is an explicit one-time code
// (or the complete callback URL) and skips opening a browser.
type OAuthHooks struct {
	OnURL        func(string) error
	Code         string
	Previous     *OAuthSession
	PollInterval time.Duration
}

const oauthPollPath = "/agent/v1/oauth/get_aac_by_pagecode"

// Use a stable, app-specific UUID rather than sending the machine identifier
// or an absolute user directory. The skill allows an empty ID as a fallback.
func oauthDeviceID() string {
	path, err := DefaultSessionPath()
	if err != nil {
		return ""
	}
	dir := filepath.Dir(path)
	name := filepath.Join(dir, "oauth-device-id")
	if b, err := os.ReadFile(name); err == nil && len(b) == 36 {
		return string(b)
	}
	id, err := newUUIDv4()
	if err != nil || os.MkdirAll(dir, 0o700) != nil {
		return ""
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return ""
	}
	_, err = f.WriteString(id)
	if f.Close() != nil || err != nil {
		return ""
	}
	return id
}

func authorizationURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" {
		host := strings.ToLower(u.Hostname())
		if host == "quark.cn" || strings.HasSuffix(host, ".quark.cn") {
			return u, nil
		}
	}
	return nil, errors.New("夸克返回了无效的授权地址")
}

// OpenBrowser launches a verified Quark URL without passing it to a shell.
func OpenBrowser(raw string) error {
	u, err := authorizationURL(raw)
	if err != nil {
		return err
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", u.String())
	case "darwin":
		cmd = exec.Command("open", u.String())
	default:
		cmd = exec.Command("xdg-open", u.String())
	}
	if err := cmd.Start(); err != nil {
		return errors.New("无法启动默认浏览器，请手动打开授权链接")
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func parseOAuthCode(input string) (string, error) {
	code := strings.TrimSpace(input)
	if strings.Contains(code, "://") {
		u, err := url.Parse(code)
		if err != nil {
			return "", ErrOAuthCode
		}
		code = u.Query().Get("code")
		if code == "" {
			code = u.Query().Get("agent_auth_code")
		}
	}
	if code == "" || len(code) > 8192 || strings.ContainsAny(code, " \t\r\n\x00") {
		return "", ErrOAuthCode
	}
	return code, nil
}

// LoginWithOAuth follows the third-party Skill's page-code flow. It runs on a
// fresh client before it is shared with the browser, DAV or transfer workers.
func (c *Client) LoginWithOAuth(ctx context.Context, hooks OAuthHooks) (AccountInfo, error) {
	if err := ctx.Err(); err != nil {
		return AccountInfo{}, err
	}
	if c.IsOAuth() || c.store.Header() != "" || c.NativeAuth() != nil {
		return AccountInfo{}, errors.New("请使用独立客户端进行 OAuth 登录")
	}
	device := map[string]string{
		"client_device_id": oauthDeviceID(),
		"device_name":      "quarkdav (" + runtime.GOOS + ")",
		"agent_id":         oauthAgentID,
		"work_dir":         "quarkdav",
	}
	var code, deviceID string
	var err error
	if hooks.Code != "" {
		code, err = parseOAuthCode(hooks.Code)
	} else {
		code, deviceID, err = c.requestOAuthCode(ctx, device, hooks)
	}
	if err != nil {
		return AccountInfo{}, err
	}
	q := url.Values{"agent_auth_code": {code}}
	for k, v := range device {
		q.Set(k, v)
	}
	var grant struct {
		Status       string          `json:"status"`
		UserID       json.RawMessage `json:"user_id"`
		DeviceID     string          `json:"device_id"`
		AccessToken  string          `json:"access_token"`
		RefreshToken string          `json:"refresh_token"`
	}
	err = c.oauthRequest(ctx, http.MethodGet, "/agent/v1/oauth/agent_auth_code", q, nil, &grant, nil, OAuthSession{})
	if err != nil {
		return AccountInfo{}, err
	}
	if grant.DeviceID != "" {
		deviceID = grant.DeviceID
	}
	userID, _ := rawJSONScalar(grant.UserID)
	session := OAuthSession{UserID: userID, DeviceID: deviceID, AccessToken: grant.AccessToken, RefreshToken: grant.RefreshToken}
	switch grant.Status {
	case "confirmed", "install_confirmed":
	case "second_confirmed":
		// The service may acknowledge an existing grant without returning
		// new tokens. Never reuse another account's session.
		if hooks.Previous == nil || !hooks.Previous.valid() || hooks.Previous.UserID != userID {
			return AccountInfo{}, ErrOAuthPrevious
		}
		session = *hooks.Previous
		if grant.RefreshToken != "" {
			session.RefreshToken = grant.RefreshToken
		}
		if deviceID != "" {
			session.DeviceID = deviceID
		}
	case "cancelled", "canceled", "denied", "rejected":
		return AccountInfo{}, ErrOAuthDenied
	default:
		return AccountInfo{}, ErrOAuthCode
	}
	if !session.valid() {
		return AccountInfo{}, ErrOAuthCode
	}
	c.oauth = &oauthState{session: session}
	account, err := c.oauthAccountInfo(ctx)
	if err != nil {
		c.oauth = nil
		return AccountInfo{}, err
	}
	return account, nil
}

func (c *Client) requestOAuthCode(ctx context.Context, device map[string]string, hooks OAuthHooks) (string, string, error) {
	params := map[string]string{"client_id": oauthClientID, "is_cloud_agent": "false", "is_unsure_agent": "false"}
	for k, v := range device {
		params[k] = v
	}
	if hooks.Previous != nil && hooks.Previous.valid() {
		params["current_user_id"] = hooks.Previous.UserID
	}
	var page struct {
		URL      string `json:"authorize_page_url"`
		Code     string `json:"page_code"`
		DeviceID string `json:"device_id"`
	}
	if err := c.oauthRequest(ctx, http.MethodPost, "/agent/v1/get_authorize_page_url", nil, params, &page, nil, OAuthSession{}); err != nil {
		return "", "", err
	}
	u, err := authorizationURL(page.URL)
	if err != nil || page.Code == "" {
		return "", "", errors.New("未取得有效的夸克授权页面")
	}
	q := u.Query()
	q.Set("client_id", oauthClientID)
	q.Set("scope", "clouddrive.base clouddrive.netdisk")
	q.Set("redirect_uri", "")
	if !q.Has("device_id") && page.DeviceID != "" {
		q.Set("device_id", page.DeviceID)
	}
	for _, k := range []string{"client_device_id", "device_name", "agent_id"} {
		q.Set(k, device[k])
	}
	u.RawQuery = q.Encode()
	open := hooks.OnURL
	if open == nil {
		open = OpenBrowser
	}
	if err := open(u.String()); err != nil {
		return "", "", err
	}
	interval := hooks.PollInterval
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Minute)
		defer cancel()
	}
	poll := url.Values{"page_code": {page.Code}}
	for {
		var result struct {
			Status string `json:"status"`
			Code   string `json:"agent_auth_code"`
		}
		err := c.oauthRequest(ctx, http.MethodGet, oauthPollPath, poll, nil, &result, nil, OAuthSession{})
		if err != nil {
			return "", "", err
		}
		switch result.Status {
		case "success":
			if result.Code != "" {
				return result.Code, page.DeviceID, nil
			}
		case "expired":
			return "", "", ErrOAuthCode
		case "cancelled", "canceled", "denied", "rejected":
			return "", "", ErrOAuthDenied
		}
		if err := sleepWithContext(ctx, interval); err != nil {
			return "", "", err
		}
	}
}
