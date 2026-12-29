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
	if b := m.buffer; b != nil {
		label := "预缓存"
		if w >= 66 {
			label = "启播预缓存"
		}
		return progressLine(w, label, b.item.FileName, b.total.Load(), &b.meter)
	}
	t := m.job
	label := "下载"
	switch t.kind {
	case transferCache:
		label = "本地缓存"
	case transferUpload:
		label = "上传"
		if t.bytes.Load() == 0 {
			label = "校验"
		}
	}
	return progressLine(w, label, t.item.FileName, t.item.Size, &t.meter)
}

func progressLine(w int, label, name string, total int64, t *meter) line {
	n := t.bytes.Load()
	ratio, percent := 0.0, " --.-%"
	if total > 0 {
		shown := n
		if len(t.samples) > 0 && n < total {
			shown = t.shown
		}
		ratio = min(1, float64(shown)/float64(total))
		tenths := int(ratio * 1000)
		percent = fmt.Sprintf("%3d.%d%%", tenths/10, tenths%10)
	}
	summary := label + " " + percent + "  "
	stats := fmt.Sprintf("%10s/s", size(t.speed))
	if w >= 84 {
		target := "--"
		if total > 0 {
			target = size(total)
		}
		stats += fmt.Sprintf("  %10s / %-10s", size(n), target)
	}
	cancel := buttons(w, button{"x", "取消"})
	room := w - cancel.width() - lipgloss.Width(summary) - len(stats)
	if room >= 12 {
		width := min(32, w/4, max(8, room-13))
		summary += progressBar(width, ratio) + "  "
		room -= width + 2
	}
	summary += stats
	if room >= 8 {
		summary += "  " + muted.Render(fileLabel(clean(name), room-3))
	}
	return sides(text(summary), cancel, w)
}

func progressBar(width int, ratio float64) string {
	steps := int(ratio * float64(width*8))
	fill := strings.Repeat("█", steps/8)
	if part := steps % 8; part != 0 {
		fill += string([]rune(" ▏▎▍▌▋▊▉")[part])
	}
	return aqua.Render(fill) + edge.Render(strings.Repeat("─", width-(steps+7)/8))
}

// All lists use the same row budget for drawing, paging and hit testing.
// listFrame can trade spacing and headings for a two-line selection preview.
func (m *model) rows() int {
	n := m.height - 9
	if m.height >= 20 {
		n -= 2
	}
	if m.buffer != nil || m.job != nil {
		n--
	}
	return max(1, n)
}

func (m *model) listFrame(path, tools line, rows []line, actions line, preview bool) []line {
	lines := []line{path, tools}
	// Reserve the same space for every selection in the visible range.
	// Otherwise a long name could move the row between two mouse clicks.
	if preview && m.height < 20 {
		rows = rows[1:] // trade the column headings for the second name line
	} else if !preview && m.height >= 20 {
		lines = append(lines, line{})
	}
	lines = append(lines, rows...)
	if preview {
		lines = append(lines, m.namePreview(m.span())...)
	} else {
		lines = append(lines, line{})
	}
	return append(lines, actions)
}

// Keep episode numbers and file extensions visible in narrow columns.
func fileLabel(name string, w int) string {
	if w < 8 {
		return cut(name, w)
	}
	if lipgloss.Width(name) <= w {
		return name
	}
	right := tail(name, w-2*w/5)
	return ansi.Truncate(name, w-lipgloss.Width(right), "") + right
}

func fileRow(i int, name, extra string, selected, dir bool, w int) line {
	icon, color := "· ", muted
	switch {
	case dir:
		icon, color = "▸ ", blue
	case isVideo(name):
		icon, color = "▶ ", aqua
	case isMedia(name):
		icon, color = "♪ ", blue
	case isSubtitle(name):
		icon = "≡ "
	}
	width := w - 5 - lipgloss.Width(extra)
	label := fit(fileLabel(name, width), width)
	if selected {
		return indexed("row", i, focus.Render("› "+icon+label+extra+" "))
	}
	if dir {
		label = blue.Render(label)
	}
	return indexed("row", i, "  "+color.Render(icon)+label+muted.Render(extra)+" ")
}

func isSubtitle(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".srt", ".vtt", ".ass", ".ssa":
		return true
	}
	return false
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

const sizeWidth = 11

// Give titles priority over metadata. Keep column widths stable across
// selections in the visible window, even when the list has a scrollbar.
func listColumns(lw, widest int, dateLabel string) (meta, dateFormat string) {
	available := lw - 5 - widest
	if lw < 48 || available < sizeWidth {
		return "", ""
	}
	meta = spaces(sizeWidth-4) + "大小"
	const date, timestamp = "2006-01-02", "2006-01-02 15:04"
	dateSpace := available - sizeWidth - 3
	switch {
	case lw >= 84 && dateSpace >= len(timestamp):
		dateFormat = timestamp
	case lw >= 66 && dateSpace >= len(date):
		dateFormat = date
	}
	if dateFormat != "" {
		meta += "   " + fit(dateLabel, len(dateFormat))
	}
	return meta, dateFormat
}

func (m *model) breadcrumbs(w int) line {
	b := &m.browser
	root := hot("crumb", blue.Render("我的网盘"))
	if b.query != "" || b.videosOnly {
		label := "筛选"
		if b.videosOnly {
			label = "仅视频"
		}
		if b.query != "" {
			label += "  " + cut(clean(b.query), w/3)
		}
		filter := hot("esc", focus.Render(" "+label+" × "))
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
	back, video, folder := "上级", "仅视频", "新建目录"
	if b.query != "" || b.videosOnly {
		back = "清除"
	}
	if b.videosOnly {
		video = "全部类型"
	}
	if w < 52 {
		folder, video = "新建", "视频"
		if b.videosOnly {
			video = "全部"
		}
	}
	nav := []button{{"left", back}, {"/", "筛选"}, {"v", video}, {"r", "刷新"}}
	tools := toolbar(w, nav, []button{{"n", folder}, {"u", "上传"}})
	f, selected := b.selected()
	videoSelected := selected && !f.IsDir() && isVideo(f.FileName)
	cached := videoSelected && m.cache.find(cacheKey(f)) >= 0
	open := "打开"
	if selected && !f.IsDir() {
		open = "下载"
		if isMedia(f.FileName) {
			open = "播放"
			if cached {
				open = "本地播放"
			}
			if w >= 70 {
				open += " · " + playerNames[m.player]
			}
		}
	}
	copyLabel, export, importList := "复制地址", "导出列表", "导入播放器"
	if m.player == infuse {
		importList = "连接指南"
	}
	if w < 56 {
		copyLabel, export, importList = "复制", "导出", "导入"
		if m.player == infuse {
			importList = "指南"
		}
	}
	primary := []button{{"enter", open}}
	if videoSelected {
		label := "缓存到本地"
		if w < 60 {
			label = "缓存"
		}
		if cached {
			label = "已缓存"
		} else if m.job != nil && m.job.kind == transferCache && m.job.item.FID == f.FID {
			label = "缓存中"
		}
		primary = append(primary, button{"z", label})
	}
	if selected && !f.IsDir() && isMedia(f.FileName) {
		primary = append(primary, button{"d", "下载"})
	}
	primary = append(primary, button{"c", copyLabel})
	if selected && m.client.IsOAuth() {
		primary = append(primary, button{"s", "分享"})
	}
	actions := toolbar(w, primary, []button{{"m", export}, {"a", importList}})
	n := m.rows()
	if !selected {
		hint := "文件夹是空的"
		action := buttons(w, button{"u", "上传文件"}, button{"n", "新建目录"})
		if b.query != "" || b.videosOnly {
			hint = "没有匹配的文件"
			action = buttons(w, button{"esc", "清除筛选"})
		}
		return m.listFrame(path, tools, place([]line{text(muted.Render(hint)), {}, action}, w, n+1), line{}, false)
	}

	const panelWidth = 32
	lw := w
	var info []line
	if w >= 100 && n >= 12 {
		lw -= panelWidth
		info = m.details(panelWidth-3, n+1)
	}
	scroll := len(b.items) > n
	if scroll {
		lw--
	}
	// Give names priority over metadata. Only inspect the visible window,
	// even in very large folders.
	widest := 0
	for _, item := range b.items[b.top:min(b.top+n, len(b.items))] {
		widest = max(widest, lipgloss.Width(clean(item.FileName)))
	}
	meta, dateFormat := listColumns(lw, widest, "修改时间")
	preview := info == nil && widest > lw-5
	rows := make([]line, 1, n+1)
	rows[0] = join(nameHeading(lw-1-lipgloss.Width(meta), !preview && info == nil), text(soft.Render(meta+" ")))
	for j := 0; j < n; j++ {
		i := b.top + j
		var l line
		if i < len(b.items) {
			item := b.items[i]
			extra := ""
			if meta != "" {
				extra = size(item.Size)
				if item.IsDir() {
					extra = "文件夹"
				}
				extra = spaces(sizeWidth-lipgloss.Width(extra)) + extra
			}
			if dateFormat != "" {
				date := spaces(len(dateFormat))
				if t := item.ModTime(); !t.IsZero() {
					date = t.Local().Format(dateFormat)
				}
				extra += "   " + date
			}
			l = fileRow(i, clean(item.FileName), extra, i == b.cursor, item.IsDir(), lw)
		}
		if scroll {
			l = join(l, track(j, n, b.top, len(b.items)))
		}
		rows = append(rows, l)
	}
	if info != nil {
		divider := edge.Render(" │ ")
		if scroll {
			divider = "   "
		}
		for i, l := range rows {
			right := line{}
			if i < len(info) {
				right = info[i]
			}
			rows[i] = join(l, text(spaces(w-panelWidth-l.width())+divider), right)
		}
	}
	return m.listFrame(path, tools, rows, actions, preview)
}

func (m *model) details(w, h int) []line {
	f, _ := m.browser.selected()
	kind, detail := "文件", size(f.Size)
	switch {
	case f.IsDir():
		kind, detail = "文件夹", ""
	case isVideo(f.FileName):
		kind = "▶ 视频"
	case isMedia(f.FileName):
		kind = "♪ 音频"
	case isSubtitle(f.FileName):
		kind = "≡ 字幕"
	}
	name := f.FileName
	if !f.IsDir() {
		if ext := filepath.Ext(name); len(ext) > 1 {
			detail = cut(strings.ToUpper(clean(ext[1:])), 10) + "  ·  " + detail
		}
	}
	lines := []line{hot("f", soft.Render(fit(" "+kind+"详情", w-7)+"f 全名 "))}
	if detail != "" {
		lines = append(lines, text(aqua.Render(detail)))
	}
	var below []line
	if t := f.ModTime(); !t.IsZero() {
		below = append(below, text(muted.Render("修改于 "+t.Local().Format("2006-01-02 15:04"))))
	}
	below = append(below, line{}, rule(w))
	player := playerNames[m.player]
	if m.playerFile(m.player) == "" {
		player += " · 未检测到"
	}
	below = append(below, hot("4", blue.Render("播放器   "+player+" ›")))
	state := "配置服务"
	if m.server != nil {
		state = "本机中转"
		if m.settings.host != 0 {
			state = "局域网中转"
		}
	}
	below = append(below, hot("3", blue.Render("WebDAV   "+state+" ›")))
	if !f.IsDir() && isMedia(f.FileName) {
		below = append(below, line{}, buttons(w, button{"p", "播放"}, button{"c", "复制地址"}))
	}
	for _, part := range nameLines(name, w, h-len(lines)-len(below)) {
		lines = append(lines, hot("f", bold.Render(part)))
	}
	return append(lines, below...)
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
		tools = sides(tools, hot("saveName", muted.Render("保存 "+fileLabel(clean(p.item.FileName), w-tools.width()-6))), w)
	}
	n, lw := m.rows(), w
	if len(p.entries) > n {
		lw--
	}
	rows := make([]line, 1, n+1)
	preview := false
	for j := 0; j < n; j++ {
		i := p.top + j
		var l line
		if i < len(p.entries) {
			e := p.entries[i]
			name := clean(e.Name())
			preview = preview || lipgloss.Width(name) > lw-5
			l = fileRow(i, name, "", i == p.cursor, e.IsDir(), lw)
		} else if i == 0 {
			l = text(muted.Render("     没有更多可选项"))
		}
		rows = append(rows, join(l, track(j, n, p.top, len(p.entries))))
	}
	rows[0] = nameHeading(lw, !preview)
	return m.listFrame(path, tools, rows, actions, preview)
}
