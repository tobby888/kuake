package tui

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
	"github.com/skip2/go-qrcode"
)

type loginKind int

const (
	savedSession loginKind = iota
	scan
	importCookie
	oauth
)

type login struct {
	kind            loginKind
	cancel          context.CancelFunc
	updates         chan authMsg
	qr, status, png string
	authURL         string
}

type authMsg struct {
	login      *login
	qr, status string
	authURL    string
	client     *quark.Client
	name       string
	fromEnv    bool
	err        error
}

// An old client's in-flight response must not overwrite a newer login.
type sessionWriter struct {
	mu     sync.Mutex
	active bool
	failed atomic.Bool
	err    error
}

func (m *model) fileOperationActive() bool {
	return m.job != nil || m.buffer != nil || m.browser.loading != nil || m.links.cancel != nil
}

// Only interrupt the file view when the user can act on the prompt. A
// background download must not take keys away from an editor or another task.
func (m *model) downloadFailed(prefix string, err error) {
	if errors.Is(err, quark.ErrOAuthDownloadSizeLimit) && m.client.IsOAuth() &&
		m.page == files && !m.fileOperationActive() && m.field == noField && m.auth == nil &&
		m.picker == nil && m.outgoing == nil && m.fullName == nil && !m.confirmQuit {
		m.oauthSizeLimit = true
		m.say("", false)
		return
	}
	m.say(prefix+reason(err), true)
}

func (m *model) oauthSizeLimitKey(key string) tea.Cmd {
	switch key {
	case "esc":
		m.oauthSizeLimit = false
	case "c", "s":
		m.oauthSizeLimit = false
		if m.server != nil && m.stopService() != nil {
			return nil
		}
		m.goTo(account)
		return m.accountKey(key)
	}
	return nil
}

func (m *model) accountKey(key string) tea.Cmd {
	if key == "enter" && m.client != nil {
		return m.goTo(files)
	}
	if key != "enter" && key != "s" && key != "c" && key != "r" && key != "o" && key != "m" {
		return nil
	}
	if m.server != nil || m.fileOperationActive() {
		m.say("切换账号前请先停止服务并等待文件操作完成", true)
		return nil
	}
	switch key {
	case "o":
		return m.beginLogin(oauth, "")
	case "m":
		return m.edit(oauthCode, "")
	case "c":
		return m.edit(cookie, "")
	case "r":
		return m.beginLogin(savedSession, "")
	default:
		return m.beginLogin(scan, "")
	}
}

func (m *model) openOAuthPage() {
	m.say("", false)
	if m.openBrowser(m.auth.authURL) != nil {
		m.say("无法打开浏览器，请复制授权链接", true)
	}
}

func (m *model) loginKey(key string) tea.Cmd {
	l := m.auth
	if key == "esc" {
		m.cancelLogin()
		m.say("登录已取消", false)
	} else if key == "6" && l.kind == savedSession {
		m.cancelLogin()
		return m.goTo(caches)
	} else if key == "o" && l.qr != "" {
		m.openQR()
	} else if l.authURL != "" {
		switch key {
		case "o":
			m.openOAuthPage()
		case "c":
			authURL, copyText := l.authURL, m.copyText
			return func() tea.Msg {
				if copyText(authURL) != nil {
					return notice{"无法访问剪贴板，请尝试重新打开浏览器", true}
				}
				return notice{"已复制授权链接，请在浏览器打开，勿分享", false}
			}
		case "m":
			m.cancelLogin()
			return m.edit(oauthCode, "")
		}
	}
	return nil
}

func (m *model) beginLogin(kind loginKind, raw string) tea.Cmd {
	m.say("", false)
	ctx, cancel := context.WithCancel(m.ctx)
	l := &login{kind: kind, cancel: cancel, updates: make(chan authMsg), status: "正在校验登录会话…"}
	if kind == scan {
		l.status = "正在获取登录二维码…"
	} else if kind == oauth {
		l.status = "正在获取官方 OAuth 授权链接…"
		if raw != "" {
			l.status = "正在校验 OAuth 授权码…"
		}
	}
	m.auth = l
	session, opts := m.session, m.options
	// A new login must not inherit a previous account's credential type.
	opts.NativeAuth, opts.OAuth = nil, nil
	go func() {
		defer close(l.updates)
		timeout := 30 * time.Second
		if kind == scan {
			timeout = 5 * time.Minute
		} else if kind == oauth && raw == "" {
			timeout = time.Minute
		}
		loginCtx, stop := context.WithTimeout(ctx, timeout)
		defer stop()
		send := func(msg authMsg) {
			msg.login = l
			select {
			case l.updates <- msg:
			case <-ctx.Done():
				if msg.client != nil {
					msg.client.Close()
				}
			}
		}
		result := authMsg{}
		if kind == savedSession {
			raw = strings.TrimSpace(os.Getenv("QUARK_COOKIE"))
			result.fromEnv = raw != ""
			if !result.fromEnv {
				s, err := quark.LoadSession(session)
				if err != nil {
					send(authMsg{err: err})
					return
				}
				raw, result.name = s.Cookie, s.Nickname
				opts.NativeAuth, opts.OAuth = s.NativeAuth, s.OAuth
			}
		}
		var c *quark.Client
		if kind == oauth {
			c = quark.NewOAuthClient(opts)
		} else {
			c = quark.NewClient(quark.NewCookieStore(raw), opts)
		}
		if kind == oauth {
			hooks := quark.OAuthHooks{Code: raw, OnURL: func(url string) error {
				send(authMsg{authURL: url, status: "请在浏览器中确认夸克网盘授权"})
				return loginCtx.Err()
			}}
			if s, err := quark.LoadSession(session); err == nil {
				hooks.Previous = s.OAuth
			}
			acc, err := c.LoginWithOAuth(loginCtx, hooks)
			result.err, result.name = err, acc.Nickname
		} else if kind == scan {
			hooks := quark.LoginHooks{
				OnQRCode: func(url string) error { send(authMsg{qr: url, status: "请用夸克 App 扫码"}); return ctx.Err() },
				OnStatus: func(status quark.QRStatus, message string) {
					if status != quark.QRFailed {
						send(authMsg{status: message})
					}
				},
			}
			var acc quark.AccountInfo
			var err error
			// Production defaults to the recovered native WSG account protocol
			// and never launches the installed client. Custom gateways and
			// unit fixtures stay on public CAS; official bridge is opt-in.
			mode := strings.ToLower(strings.TrimSpace(os.Getenv("QUARKDAV_QR_MODE")))
			useDefaultHosts := opts.AuthBaseURL == "" && opts.PanBaseURL == "" && opts.DriveBaseURL == "" && opts.NativeAccountBaseURL == ""
			switch mode {
			case "native":
				acc, err = c.LoginWithNativeQR(loginCtx, hooks)
			case "official":
				if !quark.OfficialLoginAvailable() {
					err = quark.ErrOfficialLoginUnavailable
				} else {
					acc, err = c.LoginWithOfficialQR(loginCtx, hooks)
				}
			case "public":
				acc, err = c.LoginWithQR(loginCtx, hooks)
			default:
				if useDefaultHosts {
					acc, err = c.LoginWithNativeQR(loginCtx, hooks)
				} else {
					acc, err = c.LoginWithQR(loginCtx, hooks)
				}
			}
			result.err, result.name = err, acc.Nickname
		} else if !c.IsOAuth() && c.Store().Header() == "" {
			result.err = quark.ErrAuthExpired
		} else if err := c.ValidateSession(loginCtx); err != nil {
			result.err = err
		} else if result.name == "" {
			profileCtx, stop := context.WithTimeout(loginCtx, 5*time.Second)
			acc, _ := c.AccountInfo(profileCtx)
			stop()
			result.name = acc.Nickname
		}
		result.client = c
		send(result)
	}()
	return l.wait
}

func (l *login) wait() tea.Msg { return <-l.updates }
func (l *login) removePNG() {
	if l.png != "" {
		_ = os.Remove(l.png)
		l.png = ""
	}
}
func (m *model) cancelLogin() {
	if m.auth != nil {
		m.auth.cancel()
		m.auth.removePNG()
		m.auth = nil
	}
}

func (m *model) handleLogin(v authMsg) tea.Cmd {
	l := m.auth
	if l == nil || v.login != l {
		if v.client != nil && v.client != m.client {
			v.client.Close()
		}
		return nil
	}
	if v.status != "" {
		if v.qr != "" {
			l.removePNG()
			l.qr = v.qr
		}
		l.status = v.status
		if v.authURL != "" {
			l.authURL = v.authURL
			m.openOAuthPage()
		}
		return l.wait
	}
	m.cancelLogin()
	if v.err != nil {
		label := "登录失败 · " + reason(v.err)
		var loginErr *quark.LoginError
		if errors.As(v.err, &loginErr) && loginErr.Stage == quark.LoginStageCookie && loginErr.Message != "" {
			// The structured diagnostic contains names and numeric statuses
			// only. Save it so the TUI's single-line width cannot hide the
			// native account/cookie facts needed to finish the bridge.
			_, _ = quark.SaveLoginDiagnostic(loginErr.Message)
		} else if errors.As(v.err, &loginErr) && loginErr.Stage == quark.LoginStageNativeValidation && loginErr.Err != nil {
			// Validation errors are built from numeric envelope fields, the
			// response data shape and the server message; request headers and
			// credentials are never included. Keep the full line on disk too.
			diagnostic := "stage=native_session_validation; " + loginErr.Err.Error()
			if loginErr.Message != "" {
				diagnostic += " | " + loginErr.Message
			}
			_, _ = quark.SaveLoginDiagnostic(diagnostic)
		}
		if l.authURL != "" && errors.Is(v.err, context.DeadlineExceeded) {
			label = "授权超时，可按 m 粘贴授权码或按 o 重试"
		} else if errors.Is(v.err, os.ErrNotExist) {
			label = "未找到会话，按 Enter 扫码或按 o 授权"
		}
		if v.client != nil {
			v.client.Close()
		}
		m.say(label, true)
		return nil
	}
	if prev := m.persistence; prev != nil {
		prev.mu.Lock()
		prev.active = false
		prev.mu.Unlock()
		m.client.SetSessionOnChange(nil)
	}
	m.persistence = nil
	if m.links.cancel != nil {
		m.links.cancel()
	}
	m.links = linkState{}
	if m.client != nil && m.client != v.client {
		m.client.Close()
	}
	m.client, m.name = v.client, clean(v.name)
	if m.name == "" {
		m.name = "夸克用户"
	}
	m.browser = browser{}
	if !v.fromEnv {
		w := &sessionWriter{active: true}
		client, session, name := v.client, m.session, v.name
		save := func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.active {
				if err := client.SaveSession(session, name); err != nil {
					w.err = err
					w.failed.Store(true)
				} else {
					w.err = nil
				}
			}
		}
		save()
		client.SetSessionOnChange(save)
		m.persistence = w
	}
	return m.goTo(files)
}

func (m *model) openQR() {
	l := m.auth
	if l.png == "" {
		code, err := qrcode.Encode(l.qr, qrcode.Medium, 480)
		if err != nil {
			m.say("二维码生成失败，请重试", true)
			return
		}
		file, err := os.CreateTemp("", "quarkdav-login-*.png")
		if err != nil {
			m.say("无法创建临时图片", true)
			return
		}
		l.png = file.Name()
		_, writeErr := file.Write(code)
		if err := file.Close(); writeErr != nil || err != nil {
			l.removePNG()
			m.say("无法写入临时图片", true)
			return
		}
	}
	if err := openDocument(l.png); err != nil {
		m.say("请打开临时图片 "+l.png, true)
	}
}
