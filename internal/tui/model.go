// Package tui implements the interactive QuarkDAV client.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/atotto/clipboard"
	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

type page int

const (
	account page = iota
	files
	service
	players
	links
	caches
	pageCount
)

type field int

const (
	noField field = iota
	cookie
	search
	mkdir
	localPath
	port
	username
	password
	playerPath
	shareLink
	magnetLink
	oauthCode
)

var labels = []string{"", "夸克 Cookie", "筛选当前目录", "新建文件夹", "本机路径", "服务端口", "WebDAV 用户名", "WebDAV 密码", "播放器路径", "分享链接", "磁力链接", "官方 OAuth 授权码"}

type model struct {
	ctx                 context.Context
	session             string
	options             quark.Options
	width, height       int
	page                page
	notice              string
	failed, confirmQuit bool
	oauthSizeLimit      bool
	lastClick           rowClick
	timer               *time.Timer
	listBody            string
	meterTick           bool

	field       field
	input       textinput.Model
	inputOffset int
	editID      int
	auth        *login
	openBrowser func(string) error
	copyText    func(string) error
	client      *quark.Client
	name        string
	persistence *sessionWriter

	browser                browser
	cache                  cacheBrowser
	picker                 *picker
	fullName               *nameDialog
	outgoing               *shareDialog
	localDir               string
	job                    *transfer
	buffer                 *videoBuffer
	playAfterStart         string
	settings               settings
	server                 *server
	player                 int
	playerPaths            []string
	detected               detectedPlayers
	scanning, playerChosen bool
	links                  linkState
}

func newModel(ctx context.Context, session string, opts quark.Options) *model {
	return &model{ctx: ctx, session: session, options: opts, width: 80, height: 24,
		openBrowser: quark.OpenBrowser,
		copyText:    clipboard.WriteAll,
		settings:    defaultSettings(), player: localPlayers[0], playerPaths: make([]string, len(playerNames))}
}

func Run(session string, opts quark.Options) error {
	ctx, cancel := context.WithCancel(context.Background())
	m := newModel(ctx, session, opts)
	defer func() {
		cancel()
		m.cancelLogin()
		if m.links.cancel != nil {
			m.links.cancel()
			m.links.cancel = nil
		}
		if m.server != nil {
			m.server.Close()
		}
		if m.job != nil {
			<-m.job.done
		}
		if m.client != nil {
			m.client.Close()
		}
	}()
	_, err := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return err
}

type tick time.Time
type pasted struct {
	editID int
	msg    tea.Msg
}
type notice struct {
	text   string
	failed bool
}

const progressInterval = 50 * time.Millisecond

func (m *model) startMeter(s *meter) {
	s.updateSpeed(time.Now())
	// Wake the pending idle tick without starting a second refresh loop.
	if m.timer != nil {
		m.timer.Reset(progressInterval)
	}
}

func (m *model) nextTick() tea.Cmd {
	interval := 500 * time.Millisecond
	if m.job != nil || m.buffer != nil {
		interval = progressInterval
	}
	if m.timer == nil {
		m.timer = time.NewTimer(interval)
	} else {
		m.timer.Reset(interval)
	}
	ch := m.timer.C
	return func() tea.Msg { return tick(<-ch) }
}

func (m *model) Init() tea.Cmd {
	cache := m.loadCache("")
	if os.Getenv("QUARK_COOKIE") == "" {
		if _, err := os.Stat(m.session); errors.Is(err, os.ErrNotExist) {
			return tea.Batch(m.nextTick(), m.scanPlayers(), cache)
		}
	}
	return tea.Batch(m.nextTick(), m.scanPlayers(), cache, m.beginLogin(savedSession, ""))
}

func (m *model) say(text string, failed bool) {
	m.notice, m.failed = clean(text), failed
}

func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control) {
			return ' '
		}
		return r
	}, s)
}

func trimNotice(s string, max int) string {
	s = strings.Join(strings.Fields(clean(s)), " ")
	runes := []rune(s)
	if len(runes) > max {
		return string(runes[:max]) + "…"
	}
	return s
}

// Keep upstream text, signed URLs and credentials out of the terminal.
func reason(err error) string {
	switch {
	case errors.Is(err, errChecksum):
		return "下载校验失败，请刷新目录后重试"
	case errors.Is(err, context.Canceled):
		return "操作已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return "等待超时，请重试"
	}
	var login *quark.LoginError
	if errors.As(err, &login) {
		switch login.Stage {
		case quark.LoginStageToken:
			return "获取登录二维码失败（取码接口异常）"
		case quark.LoginStagePoll:
			return "查询扫码状态失败，请检查网络后重试"
		case quark.LoginStageStatus:
			if login.Status != 0 {
				return fmt.Sprintf("扫码确认未被登录服务接受（状态 %d）", login.Status)
			}
			return "扫码确认未被登录服务接受"
		case quark.LoginStageExchange:
			return "手机已确认，但换取登录凭据时网络请求失败"
		case quark.LoginStageAccount:
			return "手机已确认，但换票接口未返回账号资料"
		case quark.LoginStageValidation:
			var api *quark.APIError
			if errors.As(login.Err, &api) {
				return fmt.Sprintf("手机已确认，但新会话被网盘拒绝 (HTTP %d / %d)", api.HTTPStatus, api.Code)
			}
			return "手机已确认，但新会话未通过网盘校验"
		case quark.LoginStageNativeValidation:
			var api *quark.APIError
			if errors.As(login.Err, &api) {
				if login.Message != "" {
					return fmt.Sprintf("官方客户端已确认并下发 Cookie，但后续网盘请求仍被拒绝 (HTTP %d / %d；%s)", api.HTTPStatus, api.Code, trimNotice(login.Message, 160))
				}
				return fmt.Sprintf("官方客户端已确认并下发 Cookie，但后续网盘请求仍被拒绝 (HTTP %d / %d)", api.HTTPStatus, api.Code)
			}
			if login.Err != nil {
				msg := trimNotice(login.Err.Error(), 220)
				if login.Message != "" {
					msg += "；" + trimNotice(login.Message, 160)
				}
				return "官方客户端已确认并下发 Cookie，但后续网盘会话校验仍失败（" + msg + "）"
			}
			return "官方客户端已确认并下发 Cookie，但后续网盘会话校验仍失败"
		case quark.LoginStageCookie:
			if login.Message != "" {
				return "手机已确认，但服务没有下发登录 Cookie（" + login.Message + "）"
			}
			return "手机已确认，但服务没有下发登录 Cookie"
		case quark.LoginStageOfficialBridge:
			if login.Err != nil {
				if strings.Contains(login.Err.Error(), "running from a restricted directory") {
					return "官方客户端登录桥启动失败：请把 quarkdav.exe 复制到 %TEMP% 后运行副本（" + trimNotice(login.Err.Error(), 120) + "）"
				}
				return "官方客户端登录桥不可用或启动失败（" + trimNotice(login.Err.Error(), 160) + "）"
			}
			return "官方客户端登录桥不可用或启动失败"
		}
	}
	switch {
	case errors.Is(err, quark.ErrOAuthDenied):
		return "未获授权，请在浏览器中确认后重试"
	case errors.Is(err, quark.ErrOAuthCode):
		return "授权码无效或已过期，请按 o 重新授权"
	case errors.Is(err, quark.ErrOAuthPrevious):
		return "本机没有该账号的 OAuth 会话，请在夸克网盘 App 重新授权"
	case errors.Is(err, quark.ErrOAuthDownloadSizeLimit):
		return "OAuth 文件大小受限（23018），请改用 Cookie 登录"
	case errors.Is(err, quark.ErrOAuthUnsupported):
		return "请按 1 再按 c 导入 Cookie，OAuth 暂不支持此操作"
	case errors.Is(err, quark.ErrAuthExpired):
		return "会话已失效，请按 1 重新登录"
	case errors.Is(err, quark.ErrRateLimited):
		return "请求过于频繁，请稍后重试"
	case errors.Is(err, quark.ErrQuotaExceeded):
		return "网盘空间不足"
	case errors.Is(err, quark.ErrTooLarge):
		return "文件大小超过账号限制"
	case errors.Is(err, quark.ErrDownloadUnsupported):
		return "网盘不支持下载此文件"
	case errors.Is(err, quark.ErrInvalidName):
		return "文件名无效"
	case errors.Is(err, quark.ErrConflict), errors.Is(err, os.ErrExist):
		return "目标已存在，未覆盖同名文件"
	case errors.Is(err, quark.ErrNotFound), errors.Is(err, os.ErrNotExist):
		return "未找到文件或目录"
	case errors.Is(err, os.ErrPermission):
		return "本地访问被拒绝，请检查权限"
	}
	var api *quark.APIError
	if errors.As(err, &api) {
		return fmt.Sprintf("网盘请求失败 (HTTP %d / %d)", api.HTTPStatus, api.Code)
	}
	return "操作失败，请检查网络、会话和本地磁盘空间后重试"
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	_, m.meterTick = msg.(tick)
	if !m.meterTick {
		m.listBody = ""
	}
	defer m.ensureVisible()
	defer m.cancelStaleBuffer()
	if reply, ok := msg.(pasted); ok {
		if m.field == noField || reply.editID != m.editID {
			return m, nil
		}
		msg = reply.msg
	}
	// Only a second press on the same list item can open it. Resizes,
	// keyboard actions and replacements of the list break that sequence.
	switch msg.(type) {
	case tea.MouseMsg, tick, detectedPlayers:
	default:
		m.lastClick = rowClick{}
	}
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = v.Width, v.Height
		if m.fullName != nil {
			m.fullName.page = 0
		}
	case tea.MouseMsg:
		return m, m.mouse(v)
	case tick:
		if m.persistence != nil && m.persistence.failed.Swap(false) {
			m.persistence.mu.Lock()
			saveErr := m.persistence.err
			m.persistence.mu.Unlock()
			if saveErr != nil {
				m.say("会话刷新后保存失败："+trimNotice(saveErr.Error(), 180), true)
			} else {
				m.say("会话刷新后保存失败，请检查配置目录权限", true)
			}
		}
		if m.job != nil {
			m.job.updateSpeed(time.Time(v))
		}
		if m.buffer != nil {
			m.buffer.updateSpeed(time.Time(v))
		}
		if m.server != nil {
			m.server.updateSpeed(time.Time(v))
		}
		return m, m.nextTick()
	case authMsg:
		return m, m.handleLogin(v)
	case createdShareMsg:
		m.handleCreatedShare(v)
	case detectedPlayers:
		m.applyDetection(v)
	case listMsg:
		m.handleList(v)
	case cacheListMsg:
		m.handleCacheList(v)
	case localMsg:
		m.handleLocal(v)
	case doneMsg:
		return m, m.finishTransfer(v)
	case bufferReady:
		return m, m.finishBuffer(v)
	case serverStopped:
		if v.server == m.server {
			m.server.Close()
			m.server = nil
			m.say("WebDAV 服务意外结束，请检查监听地址", true)
		}
	case linkClipboardMsg:
		return m, m.handleClipboard(v)
	case shareLookupMsg:
		return m, m.handleShareLookup(v)
	case shareSaveMsg:
		return m, m.handleShareSave(v)
	case magnetParseMsg:
		return m, m.handleMagnetParse(v)
	case linkUpdate:
		return m, m.handleLinkUpdate(v)
	case notice:
		m.say(v.text, v.failed)
	case tea.KeyMsg:
		return m, m.key(v)
	default:
		if m.field != noField {
			var cmd tea.Cmd
			m.input, cmd = m.input.Update(msg)
			return m, cmd
		}
	}
	return m, nil
}

func (m *model) key(k tea.KeyMsg) tea.Cmd {
	key := k.String()
	if m.field != noField && key != "esc" && key != "enter" && key != "ctrl+c" && key != "ctrl+v" {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return cmd
	}
	return m.activate(key)
}

// Buttons and shortcuts share command handling and modal guards.
func (m *model) activate(key string) tea.Cmd {
	if key == "ctrl+c" {
		m.cancelBuffer()
		return tea.Quit
	}
	if m.fullName != nil {
		m.nameKey(key)
		return nil
	}
	if m.outgoing != nil {
		return m.shareKey(key)
	}
	if m.cache.confirm != nil {
		return m.confirmCacheRemoval(key)
	}
	if m.confirmQuit {
		if key == "y" || key == "Y" {
			return tea.Quit
		}
		m.confirmQuit = false
		return nil
	}
	if m.oauthSizeLimit {
		return m.oauthSizeLimitKey(key)
	}
	if m.field != noField {
		switch key {
		case "esc":
			m.endEdit()
			m.say("", false)
		case "enter":
			value, which := m.input.Value(), m.field
			m.endEdit()
			return m.submit(which, value)
		case "ctrl+v":
			// A delayed clipboard read must never populate a different field.
			id := m.editID
			return func() tea.Msg { return pasted{id, textinput.Paste()} }
		}
		return nil
	}
	if key == "q" {
		if m.job != nil || m.server != nil {
			m.confirmQuit = true
			return nil
		}
		return tea.Quit
	}
	if m.auth != nil {
		return m.loginKey(key)
	}
	if key == "f" || key == "saveName" {
		name := m.selectedName()
		if key == "saveName" && m.picker != nil {
			name = m.picker.item.FileName
		}
		if name != "" {
			m.fullName = &nameDialog{name: name}
		}
		return nil
	}
	if m.picker != nil {
		return m.pickerKey(key)
	}
	switch key {
	case "1", "2", "3", "4", "5", "6":
		return m.goTo(page(key[0] - '1'))
	case "tab", "shift+tab":
		step := page(1)
		if key == "shift+tab" {
			step = pageCount - 1
		}
		next := (m.page + step) % pageCount
		for m.client == nil && next.requiresLogin() {
			next = (next + step) % pageCount
		}
		return m.goTo(next)
	case "b":
		if m.showRollingCache() {
			m.cancelBuffer()
			m.server.fs.ClearVideoCache()
			m.say("已清除播放时的滚动缓存", false)
		}
		return nil
	case "x":
		if m.buffer != nil {
			m.cancelBuffer()
			m.say("已取消预缓存", false)
		} else if m.job != nil {
			m.job.cancel()
			m.say("正在取消传输…", false)
		}
		return nil
	}
	if m.page == account {
		return m.accountKey(key)
	}
	if m.page == players {
		return m.playerKey(key)
	}
	if m.page == caches {
		return m.cachePageKey(key)
	}
	if m.page == links {
		if m.client == nil {
			return m.goTo(account)
		}
		return m.linkKey(key)
	}
	if m.client == nil {
		return m.goTo(account)
	}
	if m.page == service {
		return m.serviceKey(key)
	}
	return m.fileKey(key)
}

func (p page) requiresLogin() bool {
	return p == files || p == service || p == links
}

func (m *model) goTo(p page) tea.Cmd {
	m.listBody = ""
	m.say("", false)
	m.playAfterStart = ""
	if m.client == nil && p.requiresLogin() {
		m.page = account
		m.say("请先扫码、使用 OAuth 或导入 Cookie 登录", true)
		return nil
	}
	m.page = p
	if p == caches {
		return m.loadCache("")
	}
	if p == files && !m.browser.loaded && m.browser.loading == nil {
		return m.list(nil, false, "")
	}
	return nil
}

func (m *model) edit(f field, value string) tea.Cmd {
	m.say("", false)
	m.field = f
	m.editID++
	m.inputOffset = 0
	in := textinput.New()
	in.Cursor.SetMode(cursor.CursorStatic)
	if f == cookie || f == password || f == oauthCode {
		in.EchoMode = textinput.EchoPassword
		in.EchoCharacter = '•'
	}
	in.SetValue(value)
	m.input = in
	return m.input.Focus()
}

func (m *model) endEdit() {
	m.field = noField
	m.input = textinput.Model{}
}

func (m *model) submit(f field, value string) tea.Cmd {
	trimmed := strings.TrimSpace(value)
	switch f {
	case oauthCode:
		if trimmed == "" {
			m.say("请输入 OAuth 授权码", true)
			return nil
		}
		return m.beginLogin(oauth, trimmed)
	case cookie:
		if len(quark.ParseCookieHeader(trimmed)) == 0 {
			m.say("请粘贴有效的 Cookie 请求头", true)
			return nil
		}
		return m.beginLogin(importCookie, trimmed)
	case search:
		m.browser.filter(trimmed)
	case mkdir:
		if err := quark.ValidateName(trimmed); err != nil {
			m.say(reason(err), true)
			return nil
		}
		return m.createFolder(trimmed)
	case localPath:
		return m.openLocal(unquotePath(trimmed))
	case playerPath:
		m.setPlayerPath(trimmed)
	case port:
		m.settings.port = trimmed
	case username:
		m.settings.user = trimmed
	case password:
		m.settings.password = value
	case shareLink:
		found := quark.ParseShareLinks(trimmed)
		if len(found) == 0 {
			m.say("未识别到夸克分享链接（示例：https://pan.quark.cn/s/…?pwd=XXXX）", true)
			return nil
		}
		return m.startShareLookup(found[0])
	case magnetLink:
		if !quark.IsMagnet(trimmed) {
			m.say("请输入 magnet:?xt=urn:btih:… 磁力链接", true)
			return nil
		}
		return m.parseMagnet(trimmed)
	}
	return nil
}

func unquotePath(p string) string {
	if len(p) > 1 && ((p[0] == '"' && p[len(p)-1] == '"') || (p[0] == '\'' && p[len(p)-1] == '\'')) {
		return p[1 : len(p)-1]
	}
	return p
}

func copyURL(url string) tea.Cmd {
	return func() tea.Msg {
		if clipboard.WriteAll(url) != nil {
			return notice{"无法访问剪贴板，请手动复制地址", true}
		}
		return notice{"地址已复制，不含账号或密码", false}
	}
}
