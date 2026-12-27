package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
	"github.com/skip2/go-qrcode"
)

func (m *model) confirmingUpload() bool {
	return m.picker != nil && m.picker.upload && m.picker.item.FileName != ""
}

func (m *model) dialog(w, h int) []line {
	pw := min(w, 70)
	cw := pw - 4
	var title string
	var body []line
	switch {
	case m.confirmQuit:
		title = "退出 QuarkDAV？"
		body = []line{{}, text(warn.Render("将停止服务并取消正在进行的传输。")), {},
			buttons(cw, button{"esc", "返回"}, button{"y", "确认退出"}), {}}
	case m.field != noField:
		title = labels[m.field]
		hint := map[field]string{
			cookie:     "粘贴 Cookie 请求头，内容将隐藏。",
			search:     "输入文件名关键词，留空清除筛选。",
			mkdir:      "在当前网盘目录中新建文件夹。",
			localPath:  "输入本机文件或目录的完整路径。",
			port:       "端口范围 1–65535，填 0 自动选择。",
			username:   "设置独立的 WebDAV 用户名。",
			password:   "请使用独立密码，留空清除密码。",
			playerPath: "输入程序或安装目录，留空恢复检测。",
		}[m.field]
		prompt := muted.Render(hint)
		if m.input.Err != nil {
			prompt = warn.Render("无法读取剪贴板，请手动粘贴。")
		}
		body = []line{{}, text(prompt), {}, m.inputLine(cw), rule(cw), {},
			buttons(cw, button{"enter", "确认"}, button{"ctrl+v", "粘贴"}, button{"esc", "取消"}), {}}
	case m.auth != nil:
		title = "登录夸克网盘"
		body = []line{{}, text(aqua.Render(clean(m.auth.status))), {}, buttons(cw, button{"esc", "取消登录"}), {}}
	case m.confirmingUpload():
		p := m.picker
		title = "确认上传"
		body = []line{{}, text(bold.Render(clean(p.item.FileName))), text(muted.Render(size(p.item.Size))), {},
			text("目标  " + tail(clean(m.browser.dir()), cw-6)), text(muted.Render("遇到同名文件时会停止上传。")), {},
			buttons(cw, button{"enter", "上传"}, button{"esc", "重新选择"}), {}}
	}
	if m.notice != "" && m.failed {
		body = append(body, text(warn.Render(m.notice)))
	}
	return place(panel(title, body, pw, h), w, h)
}

// Bubbles owns editing and validation. Keep a cell-to-rune offset for
// positioning the cursor by mouse, even when the value scrolls or is masked.
func (m *model) inputValue() []rune {
	value := []rune(clean(m.input.Value()))
	if m.input.EchoMode == textinput.EchoPassword {
		for i := range value {
			value[i] = m.input.EchoCharacter
		}
	}
	return value
}

func (m *model) ensureCursorVisible() {
	value, pos := m.inputValue(), m.input.Position()
	// Reserve four cells for the panel, two for the prompt and two for a
	// full-width cursor. Keep the left edge stable while clicking or editing.
	limit := max(0, min(m.span(), 70)-8)
	left := min(m.inputOffset, pos)
	used := lipgloss.Width(string(value[left:pos]))
	for left < pos && used > limit {
		used -= lipgloss.Width(string(value[left]))
		left++
	}
	if left > 0 && used < limit && lipgloss.Width(string(value[left:])) <= limit {
		used = lipgloss.Width(string(value[left:]))
		for left > 0 && used < limit {
			used += lipgloss.Width(string(value[left-1]))
			if used > limit {
				break
			}
			left--
		}
	}
	m.inputOffset = left
}

func (m *model) inputLine(w int) line {
	value := m.inputValue()
	pos, left := m.input.Position(), m.inputOffset
	ch, after := " ", ""
	if pos < len(value) {
		ch = string(value[pos])
		after = string(value[pos+1:])
	}
	cursor := badge.Render(ch)
	prefix := string(value[left:pos]) + cursor
	s := prefix + fit(after, w-2-lipgloss.Width(prefix))
	return join(text(aqua.Render("› ")), indexed("input", left, s))
}

// Render two modules per cell with an opaque quiet zone. Never truncate a QR.
func (m *model) qrView() []line {
	w, h := m.width, m.height
	l := m.auth
	lines := []line{text(aqua.Render(cut(clean(l.status), w)))}
	q, err := qrcode.New(l.qr, qrcode.Low)
	if err != nil {
		lines = append(lines, text(warn.Render("二维码生成失败，请重试")))
	} else {
		matrix := q.Bitmap()
		n := len(matrix)
		if n+2 <= w && (n+1)/2+4 <= h {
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
				lines = append(lines, hot("o", style.Render(b.String())))
			}
		} else {
			lines = append(lines, line{}, text(muted.Render(fmt.Sprintf("完整二维码需 %d 列、%d 行", n+2, (n+1)/2+4))))
		}
	}
	lines = append(lines, line{}, buttons(w, button{"o", "打开二维码图片"}, button{"esc", "取消"}))
	if m.notice != "" {
		lines = append(lines, text(warn.Render(cut(m.notice, w))))
	}
	return place(lines, w, h)
}
