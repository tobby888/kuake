package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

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

func (m *model) progress(w int) line {
	t := m.job
	n := t.bytes.Load()
	ratio := min(1, float64(n)/float64(max(1, t.item.Size)))
	label := "下载"
	if t.upload {
		label = "上传"
		if n == 0 {
			label = "校验"
		}
	}
	summary := fmt.Sprintf("%s %3.0f%%  ", label, ratio*100)
	if w >= 54 {
		filled := int(ratio * 12)
		summary += aqua.Render(strings.Repeat("━", filled)) + edge.Render(strings.Repeat("─", 12-filled)) + "  "
	}
	summary += size(t.speed) + "/s"
	if w >= 84 {
		summary += "   " + size(n) + " / " + size(t.item.Size)
	}
	summary += "   " + muted.Render(clean(t.item.FileName))
	return sides(text(summary), buttons(w, button{"x", "取消"}), w)
}

// Both pickers reserve three header lines, two footer lines, a path,
// toolbar, column headings and action bar. Extra space is optional.
func (m *model) rows() int {
	n := m.height - 9
	if m.height >= 20 {
		n -= 2
	}
	if m.job != nil {
		n--
	}
	return max(1, n)
}

func (m *model) listFrame(path, tools line, rows []line, actions line) []line {
	lines := []line{path, tools}
	if m.height >= 20 {
		lines = append(lines, line{})
	}
	lines = append(lines, rows...)
	if m.height >= 20 {
		lines = append(lines, line{})
	}
	return append(lines, actions)
}

func fileRow(i int, name, extra string, selected, dir bool, w int) line {
	icon := "·  "
	if dir {
		icon = "+  "
	} else if isMedia(name) {
		icon = "▶  "
	}
	label := fit(name, w-6-lipgloss.Width(extra))
	if selected {
		return indexed("row", i, focus.Render("› "+icon+label+extra+" "))
	}
	if dir {
		label = blue.Render(label)
	}
	return indexed("row", i, "  "+muted.Render(icon)+label+muted.Render(extra)+" ")
}

// The thumb shows the visible portion of the list. Clicking the track
// jumps to the corresponding entry, including the first and last ones.
func track(row, n, top, total int) line {
	if total <= n {
		return line{}
	}
	length := max(1, n*n/total)
	first := (n - length) * top / (total - n)
	cell := edge.Render("│")
	if row >= first && row < first+length {
		cell = aqua.Render("┃")
	}
	return indexed("track", row*(total-1)/max(1, n-1), cell)
}

func counter(cursor, total int) line {
	return text(muted.Render(fmt.Sprintf("  %d / %d", min(cursor+1, total), total)))
}

func (m *model) breadcrumbs(w int) line {
	b := &m.browser
	root := hot("crumb", blue.Render("我的网盘"))
	if b.query != "" {
		filter := hot("esc", focus.Render(" 筛选  "+cut(clean(b.query), w/3)+" × "))
		return sides(text(aqua.Render(tail(clean(b.dir()), w-filter.width()-1))), filter, w)
	}
	if len(b.trail) == 0 {
		return text(aqua.Render("我的网盘"))
	}
	sep := text(edge.Render("  /  "))
	trail := text(bold.Render(tail(clean(b.trail[len(b.trail)-1].name), w-root.width()-sep.width())))
	for i := len(b.trail) - 2; i >= 0; i-- {
		part := indexed("crumb", i+1, blue.Render(clean(b.trail[i].name)))
		if root.width()+2*sep.width()+part.width()+trail.width() > w {
			if root.width()+sep.width()+trail.width()+3 <= w {
				trail = join(text(muted.Render("…/ ")), trail)
			}
			break
		}
		trail = join(part, sep, trail)
	}
	return join(root, sep, trail)
}

func (m *model) fileView(w, h int) []line {
	b := &m.browser
	count := counter(b.cursor, len(b.items))
	path := sides(m.breadcrumbs(w-count.width()), count, w)
	if b.loading != nil {
		// Breadcrumbs from the old directory are inactive during navigation.
		status := []line{text(aqua.Render("正在读取目录…")), {}, buttons(w, button{"esc", "取消"})}
		if b.loading.create != "" {
			status = []line{text(aqua.Render("正在新建文件夹…"))}
		}
		return append([]line{text(path.text)}, place(status, w, h-1)...)
	}
	if !b.loaded {
		return place([]line{text(muted.Render("目录尚未加载")), {}, buttons(w, button{"r", "刷新"})}, w, h)
	}
	back := "上级"
	if b.query != "" {
		back = "清除"
	}
	tools := toolbar(w, []button{{"left", back}, {"/", "筛选"}, {"r", "刷新"}}, []button{{"n", "新建目录"}, {"u", "上传"}})
	f, selected := b.selected()
	open := "打开"
	if selected && !f.IsDir() && isMedia(f.FileName) {
		open = "播放"
	}
	copyLabel, export, importList := "复制地址", "导出列表", "导入播放器"
	if w < 52 {
		copyLabel, export, importList = "复制", "导出", "导入"
	}
	actions := toolbar(w, []button{{"enter", open}, {"d", "下载"}, {"c", copyLabel}}, []button{{"m", export}, {"a", importList}})
	n := m.rows()
	if !selected {
		hint := "文件夹是空的"
		action := buttons(w, button{"u", "上传文件"}, button{"n", "新建目录"})
		if b.query != "" {
			hint = "没有匹配的文件"
			action = buttons(w, button{"esc", "清除筛选"})
		}
		return m.listFrame(path, tools, place([]line{text(muted.Render(hint)), {}, action}, w, n+1), line{})
	}

	lw := w
	var info []line
	if w >= 96 && n >= 10 {
		lw -= 30
		info = m.details()
	}
	if len(b.items) > n {
		lw--
	}
	dates := lw >= 66
	meta := "       大小"
	if dates {
		meta += "    " + fit("修改时间", 16)
	}
	header := "     " + fit("名称", lw-6-lipgloss.Width(meta)) + meta + " "
	rows := []line{text(soft.Render(header))}
	for j := 0; j < n; j++ {
		i := b.top + j
		var l line
		if i < len(b.items) {
			item := b.items[i]
			extra := size(item.Size)
			if item.IsDir() {
				extra = "文件夹"
			}
			extra = spaces(11-lipgloss.Width(extra)) + extra
			if dates {
				date := spaces(16)
				if t := item.ModTime(); !t.IsZero() {
					date = t.Local().Format("2006-01-02 15:04")
				}
				extra += "    " + date
			}
			l = fileRow(i, clean(item.FileName), extra, i == b.cursor, item.IsDir(), lw)
		}
		rows = append(rows, join(l, track(j, n, b.top, len(b.items))))
	}
	if info != nil {
		for i, l := range rows {
			right := line{}
			if i < len(info) {
				right = info[i]
			}
			divider := edge.Render(" │ ")
			if len(b.items) > n {
				divider = "   "
			}
			rows[i] = join(l, text(spaces(w-30-l.width())+divider), right)
		}
	}
	return m.listFrame(path, tools, rows, actions)
}

func (m *model) details() []line {
	f, _ := m.browser.selected()
	kind := "文件"
	if f.IsDir() {
		kind = "文件夹"
	} else if ext := filepath.Ext(f.FileName); ext != "" {
		kind = cut(strings.ToUpper(clean(ext[1:])), 12) + "  ·  " + size(f.Size)
	} else {
		kind += "  ·  " + size(f.Size)
	}
	lines := []line{text(soft.Render(fit(" 当前选择", 27))), {}, text(aqua.Render(kind))}
	for _, s := range strings.Split(ansi.Hardwrap(cut(clean(f.FileName), 72), 26, false), "\n") {
		lines = append(lines, text(bold.Render(s)))
	}
	if t := f.ModTime(); !t.IsZero() {
		lines = append(lines, text(muted.Render(t.Local().Format("2006-01-02 15:04"))))
	}
	lines = append(lines, line{}, rule(26), hot("4", blue.Render("播放器   "+playerNames[m.player]+" ›")))
	if m.server != nil {
		return append(lines, hot("3", aqua.Render("WebDAV   "+size(m.server.speed)+"/s")))
	}
	return append(lines, hot("3", blue.Render("WebDAV   配置服务 ›")))
}

func (m *model) localView(w, h int) []line {
	p := m.picker
	if p.loading {
		return place([]line{text(aqua.Render("正在读取本机目录…"))}, w, h)
	}
	count := counter(p.cursor, len(p.entries))
	path := sides(text(bold.Render(tail(clean(p.dir), w-count.width()))), count, w)
	tools := buttons(w, button{"left", "上级"}, button{"i", "输入路径"})
	var actions line
	if len(p.entries) > 0 {
		label := "选择文件"
		if p.entries[p.cursor].IsDir() {
			label = "进入目录"
		}
		actions = buttons(w, button{"enter", label})
	}
	if !p.upload {
		// Keep Save away from the Download button on the preceding screen.
		if p.dir != "" {
			actions = sides(actions, buttons(w, button{" ", "保存到此处"}), w)
		}
		tools = sides(tools, text(muted.Render("保存 "+cut(clean(p.item.FileName), w-tools.width()-6))), w)
	}
	n, lw := m.rows(), w
	if len(p.entries) > n {
		lw--
	}
	rows := []line{text(soft.Render(fit("     名称", lw)))}
	for j := 0; j < n; j++ {
		i := p.top + j
		var l line
		if i < len(p.entries) {
			e := p.entries[i]
			l = fileRow(i, clean(e.Name()), "", i == p.cursor, e.IsDir(), lw)
		} else if i == 0 {
			l = text(muted.Render("     没有更多可选项"))
		}
		rows = append(rows, join(l, track(j, n, p.top, len(p.entries))))
	}
	return m.listFrame(path, tools, rows, actions)
}
