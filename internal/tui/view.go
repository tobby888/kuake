package tui

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

func (m *model) span() int {
	if m.width < 64 {
		return max(0, m.width-2)
	}
	if m.page == files || m.page == caches || m.picker != nil {
		return m.width - 4
	}
	return min(144, m.width-4)
}

func (m *model) View() string {
	// Meter ticks only change the footer. Keep the rendered list until
	// the next input, resize or asynchronous result.
	if m.listBody != "" {
		return m.listBody + renderLines(m.withMargin(m.footer(m.span())))
	}
	rows, n := m.layout()
	if m.meterTick && n > 0 {
		m.listBody = renderLines(rows[:n]) + "\n"
		return m.listBody + renderLines(rows[n:])
	}
	return renderLines(rows)
}

func renderLines(rows []line) string {
	lines := make([]string, len(rows))
	for i, l := range rows {
		lines[i] = l.text
	}
	return strings.Join(lines, "\n")
}

func (m *model) layout() ([]line, int) {
	if m.width < 40 || m.height < 15 {
		lines := []line{text(cut("请扩大终端至 40 × 15 以上", m.width))}
		if m.height > 1 {
			lines = append(lines, text(cut("Ctrl+C 退出", m.width)))
		}
		return lines, 0
	}
	if m.auth != nil && m.auth.qr != "" && !m.confirmQuit {
		return m.qrView(), 0
	}
	w, h := m.span(), m.height
	var rows []line
	var listEnd int
	switch {
	case m.fullName != nil:
		rows = m.fullName.view(w, h)
	case m.outgoing != nil:
		rows = m.shareView(w, h)
	case m.confirmQuit, m.oauthSizeLimit, m.cache.confirm != nil, m.field != noField, m.auth != nil, m.confirmingUpload():
		rows = m.dialog(w, h)
	default:
		head, foot := m.header(w), m.footer(w)
		if h < 20 && (m.page == files || m.page == caches || m.picker != nil) {
			// Make room for the selection without losing any clickable rows.
			head = head[:len(head)-1]
		}
		bh := h - len(head) - len(foot)
		var body []line
		switch {
		case m.picker != nil:
			body = m.localView(w, bh)
		case m.page == account:
			body = m.accountView(w, bh)
		case m.page == files:
			body = m.fileView(w, bh)
			listEnd = h - len(foot)
		case m.page == caches:
			body = m.cacheView(w, bh)
			listEnd = h - len(foot)
		case m.page == service:
			body = m.serviceView(w, bh)
		case m.page == players:
			body = m.playerView(w, bh)
		case m.page == links:
			body = m.linksView(w, bh)
		}
		rows = append(head, body...)
		for len(rows) < h-len(foot) {
			rows = append(rows, line{})
		}
		rows = append(rows[:h-len(foot)], foot...)
	}
	return m.withMargin(rows), listEnd
}

func (m *model) withMargin(rows []line) []line {
	w := m.span()
	margin := text(spaces((m.width - w) / 2))
	for i, l := range rows {
		if l.text != "" {
			rows[i] = join(margin, l.clipped(w))
		}
	}
	return rows
}

func (m *model) header(w int) []line {
	brand := text(badge.Render(" Q ") + bold.Render(" QuarkDAV"))
	if m.picker != nil {
		title := "选择下载位置"
		if m.picker.upload {
			title = "选择上传文件"
		}
		return []line{sides(brand, buttons(w, button{"esc", "取消"}), w), text(aqua.Render(title)), rule(w)}
	}

	name := muted.Render("○ 未登录")
	if m.client != nil {
		mode := "Cookie"
		if m.client.IsOAuth() {
			mode = "OAuth"
		}
		name = aqua.Render("● "+mode+" ") + bold.Render(cut(m.name, 16))
	}
	right := hot("1", name)
	if w >= 54 {
		state := muted.Render("○ WebDAV 未启动")
		if m.server != nil {
			state = aqua.Render("● WebDAV 运行中")
			if w >= 72 {
				state += muted.Render("  " + m.server.Addr)
			}
		}
		right = join(hot("3", state), text(edge.Render("   │   ")), right)
	}

	var tabs line
	for i, label := range [pageCount]string{"账号", "文件", "服务", "播放器", "转存", "缓存"} {
		key := strconv.Itoa(i + 1)
		name := key + " " + label
		switch {
		case w >= 67:
			name = "  " + name + "  "
		case w >= 55:
			name = " " + name + " "
		case w < 44:
			name = key + label
		}
		style := muted
		if m.page == page(i) {
			style = badge
			name = "›" + strings.TrimPrefix(name, " ")
		}
		if i != 0 {
			tabs = join(tabs, text(" "))
		}
		tabs = join(tabs, hot(key, style.Render(name)))
	}
	return []line{sides(brand, right, w), tabs, rule(w)}
}

func (m *model) showRollingCache() bool {
	return m.server != nil && m.server.fs != nil && !m.options.DisablePrefetch && m.picker == nil && m.page != account && m.page != caches
}

func (m *model) playbackStatus(w int) line {
	if m.server == nil || m.picker != nil || m.page == account || m.page == caches {
		return rule(w)
	}
	s := m.server
	stats := hot("3", muted.Render("中转  ")+aqua.Render(size(s.speed)+"/s"))
	if w >= 76 {
		stats = join(stats, hot("3", muted.Render(fmt.Sprintf("   活跃请求 %d", s.active.Load()))))
	}
	if !m.showRollingCache() {
		return sides(stats, text(muted.Render("预取已关闭")), w)
	}
	cache := text(muted.Render("临时视频缓存  ") + bold.Render(size(s.fs.VideoCacheSize())))
	clear := buttons(w, button{"b", "清除缓存"})
	if stats.width()+cache.width()+clear.width()+6 <= w {
		cache = join(stats, text(edge.Render("  │  ")), cache)
	}
	return sides(cache, clear, w)
}

func (m *model) footer(w int) []line {
	out := []line{}
	if m.buffer != nil || m.job != nil {
		out = append(out, m.progress(w))
	}
	hint := "点击按钮或按对应快捷键"
	shortHint := "点击按钮操作"
	nav := join(hot("tab", blue.Render("Tab")+muted.Render(" 切页")), text("   "), hot("q", blue.Render("q")+muted.Render(" 退出")))
	switch {
	case m.picker != nil:
		hint = "单击选中  ·  双击打开  ·  滚轮滚动"
		nav = line{}
	case m.page == files:
		hint = "↑↓ 选择   双击打开   / 筛选   v 仅视频"
		shortHint = "↑↓ 选择  双击打开"
		if m.browser.videosOnly {
			hint = "↑↓ 选择   双击播放   Esc 清除筛选"
		}
		if item, ok := m.browser.selected(); ok && !item.IsDir() && isVideo(item.FileName) {
			hint = "双击播放   z 本地缓存   d 下载   f 全名"
			shortHint = "z 本地缓存  d 下载"
		}
	case m.page == caches:
		hint = "双击本地播放   d 删除缓存   f 全名"
		shortHint = "双击播放  d 删除"
		if len(m.cache.items) == 0 {
			hint = "本地缓存可离线播放"
		}
	case m.page == players:
		hint = "点击播放器或用 ← → 切换"
	case m.page == service:
		hint = "WebDAV 只读中转"
	case m.page == links:
		hint = "s 分享链接   m 磁力链接   v 嗅探剪贴板   Enter 确认"
		if m.client.IsOAuth() {
			hint = "s 分享链接   v 嗅探剪贴板   Enter 确认"
		}
	}
	if w-nav.width() < lipgloss.Width(hint)+2 {
		hint = shortHint
	}
	msg := text(muted.Render(hint))
	if m.notice != "" {
		nav = line{}
		if m.picker == nil {
			nav = hot("q", blue.Render("q")+muted.Render(" 退出"))
		}
		msg = text(aqua.Render("· " + tail(m.notice, w-nav.width()-3)))
		if m.failed {
			msg = text(warn.Render(cut("! "+m.notice, w-nav.width()-1)))
		}
	}
	return append(out, m.playbackStatus(w), sides(msg, nav, w))
}

// Keep the action and its shortcut on a single, full-width click target.
func option(key, name, value string, w int) line {
	style := soft
	if key == "enter" {
		style = badge
	}
	right := keyName(key)
	if value != "" {
		name = keyName(key) + "  " + name
		right = cut(value, w-lipgloss.Width(name)-5) + " ›"
	}
	return hot(key, style.Render(" "+fit(name, w-lipgloss.Width(right)-2)+right+" "))
}

func (m *model) accountView(w, h int) []line {
	loggedIn := m.client != nil
	title, detail, note := "登录夸克网盘", "选择登录方式", "请勿分享二维码、授权码或 Cookie"
	if loggedIn {
		title, detail, note = "已登录  "+cut(m.name, 18), "Cookie · 当前会话保存在本机", "重新登录会替换本机会话"
		if m.client.IsOAuth() {
			detail = "官方 OAuth · 仅访问已授权文件"
		} else if m.persistence == nil {
			detail = "QUARK_COOKIE · 仅本次使用"
		}
	}
	wide := w >= 70 && h >= 13
	pw := min(46, w)
	if wide {
		pw = min(80, w-2)
	}
	cw := pw - 4
	if wide {
		cw -= 32
	}
	var actions []line
	reload := "读取已有会话"
	if loggedIn {
		actions = []line{option("enter", "打开网盘文件", "", cw), option("s", "重新扫码", "", cw)}
		reload = "重新校验"
	} else {
		actions = []line{option("enter", "扫码登录", "", cw)}
	}
	actions = append(actions,
		option("o", "官方 OAuth 登录", "", cw),
		option("m", "输入授权码", "", cw),
		option("c", "导入 Cookie", "", cw),
		option("r", reload, "", cw))
	body := []line{{}, text(bold.Render(detail)), {}}
	for _, action := range actions {
		body = append(body, action)
		if h >= 2*len(actions)+7 {
			body = append(body, line{})
		}
	}
	body = append(body, text(muted.Render(note)), line{})
	if wide {
		cloud := []string{
			"          ▄██████▄",
			"        ▄██████████▄",
			"    ▄▄▄██████▀▀██████▄▄",
			"  ▄████████▀    ▀███████▄",
			"  ██████████▄  ▄█████████",
			"   ▀█████████▄▄████████▀",
		}
		start := (len(body) - len(cloud)) / 2
		for i, l := range body {
			art := ""
			if j := i - start; j >= 0 && j < len(cloud) {
				style := aqua
				if j >= 4 {
					style = blue
				}
				art = style.Render(cloud[j])
			}
			body[i] = join(text(fit(art, 29)+edge.Render("│")+"  "), l)
		}
	}
	return place(panel(title, body, pw, h), w, h)
}

func (m *model) serviceView(w, h int) []line {
	s := m.settings
	pw := min(w, 68)
	cw := pw - 4
	scope := "仅本机"
	if s.host > 0 {
		scope = "局域网"
	}
	user, pass := clean(s.user), "未设置"
	if user == "" {
		user = "未设置"
	}
	if s.password != "" {
		pass = "••••••••"
	}
	title := "WebDAV  ·  只读中转"
	if srv := m.server; srv != nil {
		status := sides(text(aqua.Render("● 运行中")), text(muted.Render(scope+"  ·  HTTP")), cw)
		body := []line{{}, status, {},
			hot("c", bold.Render(srv.url("/"))),
			text(muted.Render("用户名    ") + user), {},
			rule(cw),
			sides(text(muted.Render("已发送")), text(blue.Render(size(srv.bytes.Load()))), cw),
			sides(text(muted.Render("当前中转")), text(aqua.Render(size(srv.speed)+"/s")), cw),
			{}, buttons(cw, button{"enter", "连接播放器"}, button{"c", "复制地址"}, button{"s", "停止服务"}), {}}
		return place(panel(title, body, pw, h), w, h)
	}
	hint := muted.Render("仅此设备可访问。跨设备播放请切换到局域网。")
	if cw < 46 {
		hint = muted.Render("仅此设备可访问。")
	}
	if s.host > 0 {
		hint = warn.Render("HTTP 未加密，仅限可信网络。请设置独立密码。")
		if cw < 46 {
			hint = warn.Render("HTTP 未加密，仅限可信网络。")
		}
	}
	port := clean(s.port)
	if port == "" {
		port = "未设置"
	}
	actions := buttons(cw, button{"enter", "启动服务"})
	body := []line{{}}
	if m.playAfterStart != "" {
		item, _ := m.browser.selected()
		label := "▶ " + playerNames[m.player] + "  "
		body = append(body, hot("f", aqua.Render(label)+bold.Render(fileLabel(clean(item.FileName), cw-lipgloss.Width(label)))), line{})
		actions = buttons(cw, button{"enter", "启动并播放"}, button{"esc", "返回"})
	}
	for i, row := range []line{
		option("h", "监听范围", scope+"  "+s.hosts[s.host], cw),
		option("t", "服务端口", port, cw),
		option("u", "用户名", user, cw),
		option("p", "密码", pass, cw),
	} {
		if h >= 16 && i > 0 {
			body = append(body, line{})
		}
		body = append(body, row)
	}
	body = append(body, line{}, text(hint), line{}, actions, line{})
	return place(panel(title, body, pw, h), w, h)
}

func (m *model) playerView(w, h int) []line {
	pw := min(w, 74)
	cw := pw - 4
	body := []line{{}}
	var tabs line
	for _, id := range localPlayers {
		style := soft
		name, state := playerNames[id], "未找到"
		if m.playerFile(id) != "" {
			state = "● 已检测"
			if m.playerPaths[id] != "" {
				state = "● 已指定"
			}
		} else if m.scanning {
			state = "检测中…"
		}
		if m.player == id {
			style = badge
			name = "› " + name
		} else if h >= 15 {
			name = "  " + name
		}
		if h >= 15 {
			row := fit(name, cw-2-lipgloss.Width(state)) + state
			body = append(body, indexed("player", id, style.Render(" "+row+" ")))
			continue
		}
		if m.playerFile(id) != "" {
			name += " ●"
		}
		if tabs.text != "" {
			tabs = join(tabs, text(" "))
		}
		tabs = join(tabs, indexed("player", id, style.Render(" "+name+" ")))
	}
	if tabs.text != "" {
		body = append(body, tabs)
	}
	file := m.playerFile(m.player)
	var status string
	switch {
	case m.scanning:
		status = blue.Render("正在检测本机播放器…")
	case file == "":
		status = warn.Render("未找到程序，请检查安装位置")
	default:
		status = muted.Render(tail(clean(file), cw))
	}
	body = append(body, line{}, text(status), buttons(cw, button{"r", "重新检测"}, button{"e", "指定路径"}), line{})
	if h >= 15 {
		mode := "内存预读"
		if m.options.DisablePrefetch {
			mode = "预取已关闭"
		} else if usesVideoCache(m.player) {
			mode = "滚动缓存"
		}
		body = append(body, rule(cw), sides(text(aqua.Render("WebDAV")), text(muted.Render(mode)), cw))
	}
	actions := []button{{"enter", "配置服务"}}
	if m.server == nil {
		body = append(body, text(muted.Render("WebDAV 未启动")))
		if m.client == nil {
			actions = []button{{"1", "前往登录"}}
		}
	} else {
		host, port, _ := net.SplitHostPort(m.server.Addr)
		user := clean(m.settings.user)
		if user == "" {
			user = "留空"
		}
		body = append(body, hot("c", blue.Render(m.server.url("/"))), text(muted.Render("主机 "+host+"   端口 "+port+"   路径 /")), text(muted.Render("用户名 "+user+"   协议 WebDAV (HTTP)")))
		actions = []button{{"enter", "选择文件"}, {"c", "复制地址"}}
	}
	if cw >= 52 && len(body)+7 <= h {
		guide := []string{
			"Alt+F12 打开远程连接，选择 WebDAV 并关闭 SSL。",
			"在 Infuse 的「添加文件」中添加 WebDAV 共享。",
			"也可将文件地址粘贴到 VLC 的网络串流。",
			"启用认证时，请在支持 WebDAV 登录的客户端中播放。",
		}
		body = append(body, line{}, text(muted.Render(guide[m.player])))
	}
	body = append(body, line{}, buttons(cw, actions...), line{})
	return place(panel("本机播放器", body, pw, h), w, h)
}
