package tui

import (
	"fmt"

	"github.com/charmbracelet/lipgloss"
)

func (m *model) cacheView(w, h int) []line {
	b := &m.cache
	if b.loading != nil {
		return place([]line{text(aqua.Render("正在读取本地缓存…"))}, w, h)
	}
	var total int64
	for _, v := range b.items {
		total += v.size
	}
	summary := aqua.Render("本地缓存") + muted.Render(fmt.Sprintf("  %d 部 · ", len(b.items))) + bold.Render(size(total))
	head := sides(text(summary), buttons(w, button{"r", "刷新"}), w)
	dir := clean(newCacheStore(m.session).dir)
	location := text(muted.Render("目录  " + tail(dir, w-6)))
	if len(b.items) == 0 {
		hint := "在文件页选中视频，按 z 缓存到本地"
		action := button{"2", "浏览文件"}
		if m.client == nil {
			action = button{"1", "前往登录"}
		}
		status := []line{text(bold.Render("暂无本地视频")), text(muted.Render(hint)), {}, buttons(w, action)}
		if b.readFailed {
			status = []line{text(warn.Render("无法读取缓存目录")), text("请检查目录权限后按 r 刷新")}
		} else if t := m.job; t != nil && t.kind == transferCache {
			status = []line{text(aqua.Render("正在缓存到本地")), text(fileLabel(clean(t.item.FileName), w)), {},
				text(muted.Render("校验完成后即可在这里播放"))}
		}
		return append([]line{head, location}, place(status, w, h-2)...)
	}

	n, lw := m.rows(), w
	if len(b.items) > n {
		lw--
	}
	widest := 0
	for _, v := range b.items[b.top:min(b.top+n, len(b.items))] {
		widest = max(widest, lipgloss.Width(clean(v.name)))
	}
	meta, dateFormat := listColumns(lw, widest, "缓存时间")
	if meta == "" {
		v := b.items[b.cursor]
		location = sides(text(muted.Render("选中  ")+bold.Render(size(v.size))), counter(b.cursor, len(b.items)), w)
	}
	preview := widest > lw-5
	rows := make([]line, 1, n+1)
	rows[0] = join(nameHeading(lw-1-lipgloss.Width(meta), !preview), text(soft.Render(meta+" ")))
	for j := 0; j < n; j++ {
		i := b.top + j
		var row line
		if i < len(b.items) {
			v := b.items[i]
			extra := ""
			if meta != "" {
				extra = fmt.Sprintf("%*s", sizeWidth, size(v.size))
			}
			if dateFormat != "" {
				extra += "   " + v.saved.Local().Format(dateFormat)
			}
			row = fileRow(i, clean(v.name), extra, i == b.cursor, false, lw)
		}
		rows = append(rows, join(row, track(j, n, b.top, len(b.items))))
	}
	play := []button{{"enter", "本地播放"}}
	if w >= 56 {
		play = append(play, button{"4", playerNames[m.player]})
	}
	actions := toolbar(w, play, []button{{"d", "删除缓存"}})
	return m.listFrame(head, location, rows, actions, preview)
}
