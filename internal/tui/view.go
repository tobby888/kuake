package tui

import (
	"fmt"
	"net"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/skip2/go-qrcode"
)

// Keep the terminal's own background. Only focused controls have a filled bar.
var (
	aqua  = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#007162", Dark: "#57E2C2"}).Bold(true)
	muted = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#55657E", Dark: "#96A6BE"})
	blue  = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#305ABE", Dark: "#94BAFF"})
	warn  = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "#B13618", Dark: "#FF9D80"}).Bold(true)
	bold  = lipgloss.NewStyle().Bold(true)
	focus = lipgloss.NewStyle().Foreground(lipgloss.Color("#B7FFF0")).Background(lipgloss.Color("#153F4D")).Bold(true)
	badge = lipgloss.NewStyle().Foreground(lipgloss.Color("#092E34")).Background(lipgloss.Color("#65E6C0")).Bold(true)
)

func cut(s string, w int) string { return ansi.Truncate(s, max(1, w), "…") }
func fit(s string, w int) string {
	s = cut(s, w)
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}
func (m *model) span() int { return max(36, min(108, m.width-4)) }
func (m *model) rows() int {
	rows := m.height - 12
	if m.span() < 62 {
		rows -= 2
	}
	if m.job != nil {
		rows--
	}
	return max(1, rows)
}

// Keep the current folder or file visible when its ancestors do not fit.
func tail(s string, w int) string {
	if n := lipgloss.Width(s); n > w {
		return ansi.TruncateLeft(s, n-w+1, "…")
	}
	return s
}

func columns(left, right []string, width int) []string {
	for len(left) < len(right) {
		left = append(left, "")
	}
	for i, line := range left {
		detail := ""
		if i < len(right) {
			detail = right[i]
		}
		left[i] = fit(line, width) + muted.Render("  │  ") + detail
	}
	return left
}

func size(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	d := float64(n)
	for _, unit := range []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB"} {
		d /= 1024
		if d < 1024 {
			return fmt.Sprintf("%.1f %s", d, unit)
		}
	}
	return "—"
}

func (m *model) header() []string {
	name := "未登录"
	if m.name != "" {
		name = cut(m.name, 20)
	}
	status := muted.Render("○ WebDAV 未启动")
	if m.server != nil {
		status = aqua.Render("● " + m.server.Addr)
	}
	w := m.span()
	right := name + "   " + status
	left := badge.Render(" Q ") + bold.Render("  QuarkDAV")
	if w < 58 {
		right = status
	}
	tabs := []string{}
	for i, label := range []string{"账号", "文件", "服务", "播放器"} {
		v := fmt.Sprintf(" %d %s ", i+1, label)
		if m.page == page(i) {
			v = focus.Render("[" + strings.TrimSpace(v) + "]")
		} else {
			v = muted.Render(v)
		}
		tabs = append(tabs, v)
	}
	return []string{fit(left, w-lipgloss.Width(right)) + right, "", strings.Join(tabs, " "), muted.Render(strings.Repeat("─", w))}
}

func (m *model) View() string {
	if m.width < 40 || m.height < 15 {
		return cut("请扩大终端至 40 × 15 以上", m.width) + "\nCtrl+C 退出"
	}
	if m.auth != nil && m.auth.qr != "" && !m.confirmQuit {
		return m.qrView()
	}
	var body []string
	var keys string
	switch {
	case m.confirmQuit:
		body = []string{"", warn.Render("退出 QuarkDAV？"), "退出将停止 WebDAV 并取消进行中的文件传输。"}
		keys = "y 确认退出    其他键 返回"
	case m.auth != nil:
		body = []string{"", aqua.Render(m.auth.status)}
		keys = "Esc 取消登录"
	case m.picker != nil:
		body, keys = m.localView()
	case m.page == account:
		body, keys = m.accountView()
	case m.page == files:
		body, keys = m.fileView()
	case m.page == service:
		body, keys = m.serviceView()
	case m.page == players:
		body, keys = m.playerView()
	}
	w := m.span()
	lines := m.header()
	foot := []string{}
	if m.job != nil {
		foot = append(foot, m.progress())
	}
	if m.field != noField {
		foot = append(foot, aqua.Render(labels[m.field]), m.input.View())
		keys = "Enter 确认    Esc 取消    Ctrl+V 粘贴"
	} else if m.notice != "" {
		if m.failed {
			foot = append(foot, warn.Render("! "+m.notice))
		} else {
			foot = append(foot, aqua.Render("· "+tail(m.notice, w-2)))
		}
	}
	if m.picker == nil && !m.confirmQuit && m.field == noField && m.auth == nil {
		keys += "   Tab 切页   q 退出"
	}
	// Each shortcut wraps together with its description.
	var help []string
	for _, shortcut := range strings.Split(keys, "   ") {
		k, desc, _ := strings.Cut(strings.TrimSpace(shortcut), " ")
		if k == "" {
			continue
		}
		label := blue.Render(k) + " " + muted.Render(strings.TrimSpace(desc))
		if len(help) == 0 || lipgloss.Width(help[len(help)-1])+3+lipgloss.Width(label) > w {
			help = append(help, label)
		} else {
			help[len(help)-1] += "   " + label
		}
	}
	foot = append(foot, muted.Render(strings.Repeat("─", w)))
	for _, line := range help {
		foot = append(foot, line)
	}
	space := m.height - len(lines) - len(foot) - 1
	if len(body) > space {
		// Compact mode first removes decorative blank lines.
		compact := make([]string, 0, len(body))
		for _, s := range body {
			if s != "" {
				compact = append(compact, s)
			}
		}
		body = compact[:min(len(compact), max(0, space))]
	}
	lines = append(lines, body...)
	for len(lines) < m.height-1-len(foot) {
		lines = append(lines, "")
	}
	lines = append(lines, foot...)
	for i, s := range lines {
		lines[i] = "  " + cut(s, w)
	}
	return strings.Join(lines, "\n")
}

func (m *model) accountView() ([]string, string) {
	if m.client != nil {
		source := "本机会话文件"
		if m.persistence == nil {
			source = "QUARK_COOKIE · 仅本次使用"
		}
		return []string{"", aqua.Render("● 已登录   ") + bold.Render(m.name), muted.Render(source),
			"", badge.Render(" Enter ") + "  打开网盘文件", "", blue.Render("s") + "  重新扫码     " + blue.Render("c") + "  导入 Cookie     " + blue.Render("r") + "  重新校验",
			"", muted.Render("新登录会替换本机会话。")}, "Enter 浏览文件"
	}
	login := []string{"", aqua.Render("登录夸克网盘"), "",
		badge.Render(" Enter ") + "  用夸克 App 扫码登录",
		"   " + blue.Render("c") + "     导入浏览器 Cookie",
		"   " + blue.Render("r") + "     重新读取已有会话"}
	guide := []string{"", blue.Render("登录后可以做什么"), "",
		"2   浏览目录、上传或下载文件",
		"3   启动只读 WebDAV 服务",
		"4   检测并选择本机播放器"}
	if m.span() >= 70 && m.height >= 18 {
		login = columns(login, guide, (m.span()-5)/2)
	} else {
		login = append(login, "", muted.Render("按 2 管理文件，按 3 和 4 配置播放。"))
	}
	return append(login, "", muted.Render("会话保存在本机，请勿分享二维码或 Cookie。")), "Enter 扫码   c 导入   r 校验"
}

// Render two modules per cell with a white quiet zone on light and dark themes.
func (m *model) qrView() string {
	l := m.auth
	q, err := qrcode.New(l.qr, qrcode.Low)
	lines := []string{aqua.Render(l.status)}
	if err == nil {
		matrix := q.Bitmap()
		n := len(matrix)
		if n+2 <= m.width && (n+1)/2+4 <= m.height {
			style := lipgloss.NewStyle().Foreground(lipgloss.Color("#000000")).Background(lipgloss.Color("#FFFFFF"))
			for y := 0; y < n; y += 2 {
				var b strings.Builder
				for x := 0; x < n; x++ {
					i := 0
					if matrix[y][x] {
						i++
					}
					if y+1 < n && matrix[y+1][x] {
						i += 2
					}
					b.WriteRune([]rune(" ▀▄█")[i])
				}
				lines = append(lines, style.Render(b.String()))
			}
		} else {
			lines = append(lines, fmt.Sprintf("显示完整二维码需 %d 列、%d 行。", n+2, (n+1)/2+4))
		}
	}
	lines = append(lines, "o 打开二维码图片   Esc 取消")
	if m.notice != "" {
		lines = append(lines, warn.Render(m.notice))
	}
	return strings.Join(lines, "\n")
}

func (m *model) progress() string {
	t := m.job
	n := t.bytes.Load()
	ratio := min(1, float64(n)/float64(max(1, t.item.Size)))
	label := "下载"
	if t.upload {
		label = "上传"
		if n == 0 {
			label = "校验 / 上传"
		}
	}
	filled := int(ratio * 12)
	bar := aqua.Render(strings.Repeat("━", filled)) + muted.Render(strings.Repeat("─", 12-filled))
	return fmt.Sprintf("%s %3.0f%%  %s  x 取消  %s  %s / %s  %s", label, ratio*100, size(t.speed)+"/s", bar, size(n), size(t.item.Size), clean(t.item.FileName))
}

func row(name, extra string, selected, dir bool, w int) string {
	icon := "·  "
	if dir {
		icon = "▸  "
	}
	if selected {
		return focus.Render("› " + icon + fit(name, w-6-lipgloss.Width(extra)) + extra + " ")
	}
	if dir {
		name = blue.Render(name)
	}
	return "  " + muted.Render(icon) + fit(name, w-6-lipgloss.Width(extra)) + muted.Render(extra) + " "
}

func window(pos, total, rows int) (int, int) {
	start := min(max(pos-rows/2, 0), max(0, total-rows))
	return start, min(total, start+rows)
}
func (m *model) fileView() ([]string, string) {
	b, w := &m.browser, m.span()
	title := "网盘  " + clean(b.dir())
	if b.query != "" {
		title += "   / " + clean(b.query)
	}
	counter := fmt.Sprintf(" %d / %d", min(b.cursor+1, len(b.items)), len(b.items))
	lines := []string{fit(aqua.Render(tail(title, w-len(counter))), w-len(counter)) + muted.Render(counter)}
	if b.loading != nil {
		if b.loading.create != "" {
			return append(lines, "正在新建文件夹…"), ""
		}
		return append(lines, "正在读取目录…"), "Esc 取消"
	}
	if !b.loaded {
		return append(lines, "按 r 重新加载目录"), "r 刷新"
	}
	if len(b.items) == 0 {
		hint := "文件夹是空的，按 u 上传本机文件。"
		if b.query != "" {
			hint = "没有匹配的文件，按 Esc 清除筛选。"
		}
		lines = append(lines, "", muted.Render(hint))
	}
	details := w >= 92 && m.rows() >= 10 && len(b.items) > 0
	if details {
		w -= 32
	}
	start, end := window(b.cursor, len(b.items), m.rows())
	for i := start; i < end; i++ {
		f := b.items[i]
		extra := size(f.Size)
		if f.IsDir() {
			extra = "目录"
		}
		extra = strings.Repeat(" ", max(1, 11-lipgloss.Width(extra))) + extra
		if w >= 70 && !details {
			date := "                "
			if t := f.ModTime(); !t.IsZero() {
				date = t.Local().Format("2006-01-02 15:04")
			}
			extra += "    " + date
		}
		lines = append(lines, row(clean(f.FileName), extra, i == b.cursor, f.IsDir(), w))
	}
	if details {
		f, _ := b.selected()
		kind := size(f.Size)
		if f.IsDir() {
			kind = "文件夹"
		}
		detail := []string{muted.Render("当前选择"), ""}
		name := strings.Split(ansi.Hardwrap(cut(clean(f.FileName), 74), 26, false), "\n")
		detail = append(detail, name...)
		detail = append(detail, blue.Render(kind))
		if t := f.ModTime(); !t.IsZero() {
			detail = append(detail, muted.Render(t.Local().Format("2006-01-02 15:04")))
		}
		detail = append(detail, "", aqua.Render("播放器   "+playerNames[m.player]))
		if m.server != nil {
			detail = append(detail, "● "+size(m.server.speed)+"/s")
		} else {
			detail = append(detail, "按 3 开启 WebDAV")
		}
		lines = append(lines[:1], columns(lines[1:], detail, w)...)
	}
	return lines, "↑↓ 选择   Enter 打开   ← 返回   / 筛选   r 刷新   u 上传   d 下载   n 新建目录   p 播放   c 复制地址   m 导出列表   a 导入播放器"
}

func (m *model) localView() ([]string, string) {
	p := m.picker
	if p.upload && p.item.FileName != "" {
		return []string{"", aqua.Render("确认上传"), "", clean(p.item.FileName) + "   " + size(p.item.Size),
			"目标   " + clean(m.browser.dir()), "", muted.Render("遇到同名文件时会停止上传。")}, "Enter 上传   Esc 重新选择"
	}
	label := "下载到"
	keys := "空格 保存到此处"
	if p.upload {
		label = "选择本机文件"
		keys = "Enter 选择文件"
	}
	lines := []string{aqua.Render(label+"  ") + tail(clean(p.dir), m.span()-lipgloss.Width(label)-2)}
	if p.loading {
		return append(lines, "读取中…"), "Esc 取消"
	}
	if !p.upload {
		lines = append(lines, muted.Render("保存文件  "+clean(p.item.FileName)))
	}
	start, end := window(p.cursor, len(p.entries), m.rows())
	if len(p.entries) == 0 {
		lines = append(lines, muted.Render("没有更多可选项"))
	}
	for i := start; i < end; i++ {
		e := p.entries[i]
		lines = append(lines, row(clean(e.Name()), "", i == p.cursor, e.IsDir(), m.span()))
	}
	return lines, keys + "   → 进入   ← 上级   i 输入路径   Esc 取消"
}

func (m *model) serviceView() ([]string, string) {
	s := m.settings
	h := s.hosts[s.host]
	label := "仅本机"
	if s.host > 0 {
		label = "局域网"
	}
	user, pass := clean(s.user), "未设置"
	if user == "" {
		user = "未设置"
	}
	if s.password != "" {
		pass = "••••••••"
	}
	if srv := m.server; srv != nil {
		return []string{"", aqua.Render("● WebDAV 运行中") + "   " + label + " · 只读 · 中转", "", bold.Render(srv.url("/")),
			"用户名    " + user, "", fmt.Sprintf("活动请求  %d     当前  %s/s     已发送  %s", srv.active.Load(), size(srv.speed), size(srv.bytes.Load())),
			"", muted.Render("修改端口、地址或认证前请先停止服务。")}, "Enter 连接播放器   c 复制地址   s 停止服务"
	}
	lines := []string{"", aqua.Render("WebDAV") + "   只读 · 本机中转", "",
		blue.Render("h  监听范围") + "    " + label + "   ‹ " + h + " ›",
		blue.Render("t  服务端口") + "    " + clean(s.port),
		blue.Render("u  用户名  ") + "    " + user,
		blue.Render("p  密码    ") + "    " + pass, ""}
	if s.host == 0 {
		lines = append(lines, muted.Render("手机或 Apple TV 访问时按 h 切换到局域网。"))
	} else {
		lines = append(lines, warn.Render("仅限可信局域网。HTTP 不加密，请设置独立密码。"))
	}
	return lines, "Enter 启动   h 换地址   t 端口   u 用户名   p 密码"
}

func (m *model) playerView() ([]string, string) {
	var tabs []string
	for _, id := range localPlayers {
		name := playerNames[id]
		if m.playerFile(id) != "" {
			name = "● " + name
		}
		if id == m.player {
			name = badge.Render("[" + name + "]")
		} else {
			name = muted.Render(name)
		}
		tabs = append(tabs, name)
	}
	lines := []string{"", strings.Join(tabs, "  "), ""}
	file := m.playerFile(m.player)
	switch {
	case m.scanning:
		lines = append(lines, blue.Render("正在检测本机播放器…"))
	case file == "":
		lines = append(lines, warn.Render("未找到 "+playerNames[m.player]+"，按 e 指定路径或按 r 重新检测。"))
	default:
		source := "已检测"
		if m.playerPaths[m.player] != "" {
			source = "已指定"
		}
		lines = append(lines, aqua.Render(source+"  ")+tail(clean(file), m.span()-8))
	}
	lines = append(lines, "")
	user := clean(m.settings.user)
	if user == "" {
		user = "留空"
	}
	keys := "←→ 选择   r 重新检测   e 指定路径   Enter 配置服务"
	if m.server == nil {
		lines = append(lines, warn.Render("WebDAV 未启动，按 3 配置。"))
	} else {
		host, port, _ := net.SplitHostPort(m.server.Addr)
		lines = append(lines, bold.Render(m.server.url("/")), "主机  "+host+"   端口  "+port+"   路径  /", "用户名  "+user+"   协议  WebDAV (HTTP)")
		keys = "←→ 选择   r 重新检测   e 指定路径   Enter 选文件   c 复制地址"
	}
	lines = append(lines, "")
	switch m.player {
	case potPlayer:
		lines = append(lines, "按 Alt+F12 打开远程连接，选择 WebDAV。", "填写主机和端口，关闭 SSL。也可在文件页按 p 播放。")
	case infuse:
		lines = append(lines, "在文件页按 p 发送到 Mac 上的 Infuse。", "也可在「添加文件」中添加 WebDAV 共享并收藏目录。")
	case vlc:
		lines = append(lines, "在文件页按 c 复制媒体地址，粘贴到 VLC 的网络串流。", "也可以在文件页按 p 直接启动 VLC。")
	case mpv:
		lines = append(lines, "在文件页选中媒体，按 p 调用 mpv。", "启用认证时，可改用支持 WebDAV 登录的客户端。")
	}
	if m.player != infuse {
		lines = append(lines, blue.Render("在文件页按 a 导入当前列表，按 m 导出 M3U8。"))
	}
	if m.field == playerPath {
		hint := "可粘贴程序绝对路径或安装目录，留空恢复自动检测。"
		if m.player == infuse {
			hint = "请粘贴 Infuse.app 的绝对路径，留空恢复自动检测。"
		}
		lines = append([]string{blue.Render(hint)}, lines...)
	}
	return lines, keys
}
