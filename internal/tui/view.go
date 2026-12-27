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
	return min(144, m.width-4)
}

func (m *model) View() string {
	rows := m.layout()
	lines := make([]string, len(rows))
	for i, l := range rows {
		lines[i] = l.text
	}
	return strings.Join(lines, "\n")
}

func (m *model) layout() []line {
	if m.width < 40 || m.height < 15 {
		lines := []line{text(cut("请扩大终端至 40 × 15 以上", m.width))}
		if m.height > 1 {
			lines = append(lines, text(cut("Ctrl+C 退出", m.width)))
		}
		return lines
	}
	if m.auth != nil && m.auth.qr != "" && !m.confirmQuit {
		return m.qrView()
	}
	w, h := m.span(), m.height
	var rows []line
	switch {
	case m.confirmQuit, m.field != noField, m.auth != nil, m.confirmingUpload():
		rows = m.dialog(w, h)
	default:
		head, foot := m.header(w), m.footer(w)
		bh := h - len(head) - len(foot)
		var body []line
		switch {
		case m.picker != nil:
			body = m.localView(w, bh)
		case m.page == account:
			body = m.accountView(w, bh)
		case m.page == files:
			body = m.fileView(w, bh)
		case m.page == service:
			body = m.serviceView(w, bh)
		case m.page == players:
			body = m.playerView(w, bh)
		}
		rows = append(head, body...)
		for len(rows) < h-len(foot) {
			rows = append(rows, line{})
		}
		rows = append(rows[:h-len(foot)], foot...)
	}
	margin := text(spaces((m.width - w) / 2))
	for i, l := range rows {
		if l.text != "" {
			rows[i] = join(margin, l.clipped(w))
		}
	}
	return rows
}

func (m *model) header(w int) []line {
	brand := text(badge.Render(" Q ") + bold.Render("  QuarkDAV"))
	if m.picker != nil {
		title := "选择下载位置"
		if m.picker.upload {
			title = "选择上传文件"
		}
		return []line{sides(brand, buttons(w, button{"esc", "取消"}), w), text(aqua.Render(title)), rule(w)}
	}

	var tabs line
	for i, label := range []string{"账号", "文件", "服务", "播放器"} {
		key := strconv.Itoa(i + 1)
		pad := " "
		if w >= 54 {
			pad = "  "
		}
		name := pad + key + " " + label + pad
		style := muted
		if m.page == page(i) {
			style = badge
			name = "›" + name[1:]
		}
		if i != 0 {
			tabs = join(tabs, text(" "))
		}
		tabs = join(tabs, hot(key, style.Render(name)))
	}
	name := muted.Render("○ 未登录")
	if m.client != nil {
		name = aqua.Render("● ") + bold.Render(cut(m.name, 16))
	}
	state := muted.Render("○ WebDAV 未启动")
	if m.server != nil {
		state = aqua.Render("● WebDAV 运行中")
	}
	right := hot("1", name)
	if w >= 54 {
		right = join(right, text("   "), hot("3", state))
	}
	if brand.width()+tabs.width()+right.width()+6 <= w {
		return []line{{}, sides(join(brand, text("    "), tabs), right, w), rule(w)}
	}
	return []line{sides(brand, right, w), tabs, rule(w)}
}

func (m *model) footer(w int) []line {
	out := []line{}
	if m.job != nil {
		out = append(out, m.progress(w))
	}
	hint := "点击按钮或按对应快捷键"
	nav := join(hot("tab", blue.Render("Tab")+muted.Render(" 切页")), text("   "), hot("q", blue.Render("q")+muted.Render(" 退出")))
	switch {
	case m.picker != nil:
		hint = "单击选中  ·  双击打开  ·  滚轮滚动"
		nav = line{}
	case m.page == files:
		hint = "单击选中  ·  双击打开  ·  滚轮滚动"
	case m.page == players:
		hint = "点击播放器或用 ← → 切换"
	case m.page == service:
		hint = "WebDAV 只读中转"
	}
	if w-nav.width() < lipgloss.Width(hint)+2 {
		hint = "点击按钮操作"
		if m.page == files {
			hint = "单击选中  双击打开"
		}
	}
	msg := text(muted.Render(hint))
	if m.notice != "" {
		// Keep status messages out of the list so selecting a row never moves it.
		nav = line{}
		if m.picker == nil {
			nav = hot("q", blue.Render("q")+muted.Render(" 退出"))
		}
		msg = text(aqua.Render("· " + tail(m.notice, w-nav.width()-3)))
		if m.failed {
			msg = text(warn.Render(cut("! "+m.notice, w-nav.width()-1)))
		}
	}
	return append(out, rule(w), sides(msg, nav, w))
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
	title, detail, note := "登录夸克网盘", "请用夸克 App 扫码确认", "请勿分享二维码或 Cookie"
	if loggedIn {
		title, detail, note = "已登录  "+cut(m.name, 18), "当前会话保存在本机", "重新登录会替换本机会话"
		if m.persistence == nil {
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
	if loggedIn {
		actions = []line{option("enter", "打开网盘文件", "", cw), option("s", "重新扫码", "", cw), option("c", "导入 Cookie", "", cw), option("r", "重新校验", "", cw)}
	} else {
		actions = []line{option("enter", "扫码登录", "", cw), option("c", "导入 Cookie", "", cw), option("r", "读取已有会话", "", cw)}
	}
	body := []line{{}, text(bold.Render(detail)), {}}
	for _, action := range actions {
		body = append(body, action)
		if h >= 15 || !loggedIn {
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
		stats := fmt.Sprintf("请求 %d   %s/s   已发送 %s", srv.active.Load(), size(srv.speed), size(srv.bytes.Load()))
		body := []line{{}, text(aqua.Render("● 运行中") + "   " + scope), {}, hot("c", bold.Render(srv.url("/"))),
			text(muted.Render("用户名  ") + user), {}, text(blue.Render(stats)), {},
			text(muted.Render("服务停止后可以修改连接设置。")), {},
			buttons(cw, button{"enter", "连接播放器"}, button{"c", "复制地址"}, button{"s", "停止服务"}), {}}
		return place(panel(title, body, pw, h), w, h)
	}
	hint := muted.Render("跨设备访问时，切换到局域网地址。")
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
	body := []line{{}}
	for _, row := range []line{
		option("h", "监听范围", scope+"  "+s.hosts[s.host], cw),
		option("t", "服务端口", port, cw),
		option("u", "用户名", user, cw),
		option("p", "密码", pass, cw),
	} {
		if h >= 15 && len(body) > 1 {
			body = append(body, line{})
		}
		body = append(body, row)
	}
	body = append(body, line{}, text(hint), line{}, buttons(cw, button{"enter", "启动服务"}), line{})
	return place(panel(title, body, pw, h), w, h)
}

func (m *model) playerView(w, h int) []line {
	pw := min(w, 74)
	cw := pw - 4
	var tabs line
	for _, id := range localPlayers {
		style := soft
		if m.player == id {
			style = badge
		}
		name := playerNames[id]
		if m.playerFile(id) != "" {
			name = "● " + name
		}
		if m.player == id {
			name = "› " + name
		}
		if tabs.text != "" {
			tabs = join(tabs, text(" "))
		}
		tabs = join(tabs, indexed("player", id, style.Render(" "+name+" ")))
	}
	file := m.playerFile(m.player)
	var status string
	switch {
	case m.scanning:
		status = blue.Render("正在检测本机播放器…")
	case file == "":
		status = warn.Render("未找到 " + playerNames[m.player] + "，可指定程序路径")
	default:
		source := "已检测"
		if m.playerPaths[m.player] != "" {
			source = "已指定"
		}
		status = aqua.Render(source+"  ") + tail(clean(file), cw-8)
	}
	body := []line{{}, tabs, {}, text(status), buttons(cw, button{"r", "重新检测"}, button{"e", "指定路径"}), {}}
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
	body = append(body, line{}, buttons(cw, actions...))
	if h >= 16 && cw >= 52 {
		guide := []string{
			"Alt+F12 打开远程连接，选择 WebDAV 并关闭 SSL。",
			"在 Infuse 的「添加文件」中添加 WebDAV 共享。",
			"也可将文件地址粘贴到 VLC 的网络串流。",
			"启用认证时，请在支持 WebDAV 登录的客户端中播放。",
		}
		body = append(body, line{}, text(muted.Render(guide[m.player])))
		if m.player != infuse {
			body = append(body, text(muted.Render("文件页按 p 播放，按 a 导入列表，按 m 导出 M3U8。")))
		}
	}
	body = append(body, line{})
	return place(panel("本机播放器", body, pw, h), w, h)
}
