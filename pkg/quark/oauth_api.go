package quark

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultOpenBase = "https://open-api-drive.quark.cn"
	// Third-party client parameters distributed with quarkclouddrive 1.0.26.
	// These identify the public client. User authorization is separate.
	oauthClientID     = "third_party_agent"
	oauthSignKey      = "cf134812e2de4032bd1cb7c3727e84b3"
	oauthAgentID      = "quarkdav"
	oauthUserInfoPath = "/open/v1/user/info"
	oauthDownloadPath = "/open/v1/file/get_download_url"
	oauthRotatePath   = "/agent/v1/oauth/access_token/rotate"
)

var (
	// ErrOAuthDownloadSizeLimit is a refusal to sign a file of this size.
	// It applies to the whole file, even if the caller only needs a range.
	ErrOAuthDownloadSizeLimit = errors.New("文件大小超过官方 OAuth 下载限制，请改用 Cookie 登录后重试")
	ErrOAuthUnsupported       = errors.New("官方 Skill 通道不支持此操作，请切换到 Cookie 登录")
	ErrOAuthDenied            = errors.New("已取消夸克 OAuth 授权")
	ErrOAuthCode              = errors.New("夸克授权码无效或已过期，请重新授权")
	ErrOAuthPrevious          = errors.New("本机没有该账号的 OAuth 会话，请在夸克网盘 App 中重新授权")
)

// OAuthSession is an independent Open API grant. It never contains web cookies.
type OAuthSession struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	UserID       string `json:"user_id"`
	DeviceID     string `json:"device_id"`
}

func (s OAuthSession) valid() bool {
	return validAccessToken(s.AccessToken) && strings.TrimSpace(s.UserID) != "" &&
		strings.TrimSpace(s.DeviceID) != ""
}

// Access tokens are used in both bearer and CDN cookie headers.
func validAccessToken(token string) bool {
	return token != "" && strings.IndexFunc(token, func(r rune) bool {
		return r < 0x21 || r > 0x7e || r == ';' || r == ',' || r == '"' || r == '\\'
	}) < 0
}

type oauthState struct {
	mu        sync.Mutex
	session   OAuthSession
	onChange  func()
	refreshMu sync.Mutex
}

// IsOAuth reports whether the client uses a Skill grant instead of web cookies.
func (c *Client) IsOAuth() bool { return c != nil && c.oauth != nil }

func (s *oauthState) snapshot() OAuthSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.session
}

// A delayed response for a superseded token must not undo a newer rotation.
func (s *oauthState) rotate(old, token, refresh string) {
	s.mu.Lock()
	if s.session.AccessToken != old || !validAccessToken(token) ||
		(token == old && (refresh == "" || refresh == s.session.RefreshToken)) {
		s.mu.Unlock()
		return
	}
	s.session.AccessToken = token
	if refresh != "" {
		s.session.RefreshToken = refresh
	}
	changed := s.onChange
	s.mu.Unlock()
	if changed != nil {
		changed()
	}
}

func (c *Client) oauthDownloadCookie() string {
	return "x_pan_client_id=" + oauthClientID + ";x_pan_access_token=" + c.oauth.snapshot().AccessToken
}

func (c *Client) refreshOAuth(ctx context.Context, old OAuthSession) error {
	c.oauth.refreshMu.Lock()
	defer c.oauth.refreshMu.Unlock()
	if c.oauth.snapshot().AccessToken != old.AccessToken {
		return nil
	}
	if old.RefreshToken == "" {
		return ErrAuthExpired
	}
	var next struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
	}
	err := c.oauthRequest(ctx, http.MethodPost, oauthRotatePath, nil, map[string]string{
		"refresh_token": old.RefreshToken, "device_id": old.DeviceID,
	}, &next, nil, old)
	if err != nil {
		var api *APIError
		if errors.As(err, &api) && api.HTTPStatus < 500 && !api.Temporary() {
			return ErrAuthExpired
		}
		return err
	}
	if !validAccessToken(next.Access) {
		return ErrAuthExpired
	}
	c.oauth.rotate(old.AccessToken, next.Access, next.Refresh)
	return nil
}

func (c *Client) openAPI(ctx context.Context, method, path string, query url.Values, body, dest any) error {
	return c.openAPIWithMetadata(ctx, method, path, query, body, dest, nil)
}

func (c *Client) openAPIWithMetadata(ctx context.Context, method, path string, query url.Values, body, dest, meta any) error {
	if !c.IsOAuth() {
		return ErrAuthExpired
	}
	auth := c.oauth.snapshot()
	if !auth.valid() {
		return ErrAuthExpired
	}
	err := c.oauthRequest(ctx, method, path, query, body, dest, meta, auth)
	var api *APIError
	if !errors.As(err, &api) {
		return err
	}
	// The skill retries once on token expiry. 11017 carries a replacement
	// in the response header. Never replay an arbitrary business failure.
	switch {
	case api.Code == 11017:
		if auth.AccessToken == c.oauth.snapshot().AccessToken {
			return ErrAuthExpired
		}
	case api.Code == 11001 || api.HTTPStatus == http.StatusUnauthorized:
		if err = c.refreshOAuth(ctx, auth); err != nil {
			return err
		}
	default:
		return err
	}
	return c.oauthRequest(ctx, method, path, query, body, dest, meta, c.oauth.snapshot())
}

// oauthRequest never uses the browser/desktop transport or follows redirects.
// Keep raw URLs, authorization codes and response text out of error messages.
func (c *Client) oauthRequest(ctx context.Context, method, path string, query url.Values, body, dest, meta any, auth OAuthSession) error {
	base := c.opts.OpenBaseURL
	// The official Skill routes these two share reads through the Drive
	// gateway with bearer authentication, without the x-pan signature.
	switch path {
	case "/open/v1/share/detail":
		base, path = c.opts.DriveBaseURL, "/1/clouddrive/share/sharepage/v2/detail"
	case "/open/v1/share/page_detail":
		base, path = c.opts.DriveBaseURL, "/1/clouddrive/share/sharepage/detail"
	}
	pan := strings.HasPrefix(path, "/1/clouddrive/")
	id, err := newUUIDv4()
	if err != nil {
		return err
	}
	q := make(url.Values, len(query)+3)
	for k, v := range query {
		q[k] = v
	}
	q.Set("req_id", id)
	if auth.AccessToken != "" && path != oauthRotatePath {
		if path != oauthUserInfoPath {
			q.Set("access_token", auth.AccessToken)
		}
		if path != oauthDownloadPath {
			q.Set("device_id", auth.DeviceID)
		}
	}
	tm := strconv.FormatInt(time.Now().UnixMilli(), 10)
	sum := sha256.Sum256([]byte(method + "&" + path + "&" + tm + "&" + oauthSignKey))
	signature := hex.EncodeToString(sum[:])
	// Upload proof samples are tied to this exact request signature. On
	// authorization replay both the signature and samples must be renewed.
	if makeBody, ok := body.(oauthUploadBody); ok {
		body, err = makeBody(signature)
		if err != nil {
			return err
		}
	}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return errors.New("无法编码夸克开放平台请求")
		}
		reader = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base, "/")+path, reader)
	if err != nil || req.URL.User != nil || req.URL.Hostname() == "" ||
		(req.URL.Scheme != "https" && !(c.opts.AllowInsecure && req.URL.Scheme == "http" && isLoopbackHost(req.URL.Hostname()))) {
		return errors.New("夸克开放平台地址无效")
	}
	req.URL.RawQuery = q.Encode()
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Agent-ID", oauthAgentID)
	if !pan {
		req.Header.Set("X-Pan-Client-Id", oauthClientID)
		req.Header.Set("X-Pan-Tm", tm)
		req.Header.Set("X-Pan-Token", signature)
	}
	if auth.AccessToken != "" {
		req.Header.Set("Authorization", "Bearer "+auth.AccessToken)
	}
	resp, err := c.dataClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("夸克开放平台请求失败，请检查网络连接")
	}
	defer resp.Body.Close()
	if auth.AccessToken != "" && path != oauthRotatePath && (resp.StatusCode < 300 || resp.StatusCode == http.StatusUnauthorized) {
		if token := resp.Header.Get("X-New-Access-Token"); token != "" {
			c.oauth.rotate(auth.AccessToken, token, "")
		}
	}
	var env struct {
		Status    *int            `json:"status"`
		Errno     int             `json:"errno"`
		ErrorInfo json.RawMessage `json:"error_info"`
		Code      *int            `json:"code"`
		Data      json.RawMessage `json:"data"`
		Metadata  json.RawMessage `json:"metadata"`
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponse+1))
	if err != nil || len(raw) > maxAPIResponse || json.Unmarshal(raw, &env) != nil || env.Status == nil {
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return &APIError{Endpoint: path, HTTPStatus: resp.StatusCode}
		}
		return errors.New("夸克开放平台响应格式错误")
	}
	status := *env.Status
	if pan && status >= 100 && env.Code != nil {
		status, env.Errno = 0, *env.Code
	}
	// A page may be pending without a data object. Only polling has this
	// behavior, and HTTP errors and rate limits must still be surfaced.
	if path == oauthPollPath && resp.StatusCode == http.StatusOK && env.Errno != 429 && env.Errno != 42900 && env.Errno != 11000 &&
		(status != 0 || len(env.Data) == 0 || string(env.Data) == "null") {
		return nil
	}
	// An accepted rename can carry a warning or token-rotation code. Poll
	// that task rather than submitting the same mutation a second time.
	if path == "/open/v1/file/rename/batch" && resp.StatusCode == http.StatusOK && (status != 0 || env.Errno != 0) {
		var accepted struct {
			TaskID string `json:"task_id"`
		}
		if json.Unmarshal(env.Data, &accepted) == nil && accepted.TaskID != "" {
			status, env.Errno = 0, 0
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || status != 0 || env.Errno != 0 {
		api := &APIError{Endpoint: path, HTTPStatus: resp.StatusCode, Status: status, Code: env.Errno, Tip: driveErrorTips[env.Errno]}
		if path == oauthDownloadPath && api.Code == 23018 {
			// 23018 is generic. Only classify explicit size refusals. The
			// server can append a file identifier, so never echo error_info.
			var info string
			if json.Unmarshal(env.ErrorInfo, &info) == nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(info)), "download file size limit") {
				api.Tip = ""
				return fmt.Errorf("%w: %w", api, ErrOAuthDownloadSizeLimit)
			}
		}
		return api
	}
	if dest != nil && (len(env.Data) == 0 || string(env.Data) == "null" || json.Unmarshal(env.Data, dest) != nil) {
		return errors.New("夸克开放平台未返回有效数据")
	}
	if meta != nil && len(env.Metadata) > 0 && json.Unmarshal(env.Metadata, meta) != nil {
		return fmt.Errorf("夸克开放平台 %s 元数据格式错误", path)
	}
	return nil
}

func (c *Client) oauthAccountInfo(ctx context.Context) (AccountInfo, error) {
	var data struct {
		UserID    json.RawMessage `json:"user_id"`
		Nickname  string          `json:"nickname"`
		AvatarURL string          `json:"avatar_url"`
	}
	if err := c.openAPI(ctx, http.MethodGet, oauthUserInfoPath, nil, nil, &data); err != nil {
		return AccountInfo{}, err
	}
	id, ok := rawJSONScalar(data.UserID)
	if !ok || id != c.oauth.snapshot().UserID {
		return AccountInfo{}, ErrAuthExpired
	}
	return AccountInfo{UserID: id, Nickname: data.Nickname, AvatarURL: data.AvatarURL}, nil
}
