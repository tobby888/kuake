package tui

import (
	"context"
	"path"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

type folder struct{ fid, name string }

type browser struct {
	trail       []folder
	all, items  []quark.FileItem
	cursor, top int
	query       string
	loaded      bool
	loading     *listing
}

func folderID(trail []folder) string {
	if len(trail) == 0 {
		return "0"
	}
	return trail[len(trail)-1].fid
}

func (b *browser) dir() string {
	var names []string
	for _, f := range b.trail {
		names = append(names, f.name)
	}
	return "/" + strings.Join(names, "/")
}

func (b *browser) filter(q string) {
	b.cursor, b.top, b.query = 0, 0, q
	b.items = b.all
	if q != "" {
		b.items = nil
		lower := strings.ToLower(q)
		for _, item := range b.all {
			if strings.Contains(strings.ToLower(item.FileName), lower) {
				b.items = append(b.items, item)
			}
		}
	}
}

func (b *browser) selected() (quark.FileItem, bool) {
	if len(b.items) == 0 {
		return quark.FileItem{}, false
	}
	return b.items[b.cursor], true
}

type listing struct {
	trail        []folder
	query, focus string
	cancel       context.CancelFunc
	create       string
}
type listMsg struct {
	request *listing
	items   []quark.FileItem
	err     error
}

func (m *model) createFolder(name string) tea.Cmd {
	if m.job != nil {
		m.say("请等待传输完成再新建目录", true)
		return nil
	}
	return m.list(m.browser.trail, true, name)
}

// Replace the visible directory only after a successful response.
func (m *model) list(trail []folder, refresh bool, create string) tea.Cmd {
	b := &m.browser
	if !refresh {
		m.say("", false)
	}
	if b.loading != nil {
		b.loading.cancel()
	}
	ctx, cancel := context.WithCancel(m.ctx)
	req := &listing{trail: trail, cancel: cancel, create: create}
	if refresh && create == "" {
		req.query = b.query
		if item, ok := b.selected(); ok {
			req.focus = item.FID
		}
	} else if len(trail) < len(b.trail) {
		req.focus = b.trail[len(trail)].fid
	}
	b.loading = req
	c := m.client
	return func() tea.Msg {
		fid := folderID(trail)
		if refresh {
			c.InvalidateCache()
		}
		if create != "" {
			id, err := c.CreateFolder(ctx, fid, create)
			if err != nil {
				return listMsg{request: req, err: err}
			}
			req.focus = id
		}
		items, err := c.ListDir(ctx, fid)
		sort.SliceStable(items, func(i, j int) bool {
			a, b := items[i], items[j]
			if a.IsDir() != b.IsDir() {
				return a.IsDir()
			}
			return a.FileName < b.FileName
		})
		return listMsg{request: req, items: items, err: err}
	}
}

func (m *model) handleList(v listMsg) {
	b := &m.browser
	if v.request != b.loading {
		return
	}
	b.loading.cancel()
	b.loading = nil
	if v.err != nil {
		m.say(reason(v.err), true)
		return
	}
	b.all, b.trail, b.loaded = v.items, v.request.trail, true
	b.filter(v.request.query)
	if v.request.focus != "" {
		for i, item := range b.items {
			if item.FID == v.request.focus {
				b.cursor = i
				break
			}
		}
	}
	if v.request.create != "" {
		m.say("已创建文件夹 "+v.request.create, false)
	}
}

func moveCursor(key string, pos *int, count, rows int) bool {
	switch key {
	case "up", "k":
		*pos--
	case "down", "j":
		*pos++
	case "home", "g":
		*pos = 0
	case "end", "G":
		*pos = count - 1
	case "pgup":
		*pos -= rows
	case "pgdown":
		*pos += rows
	default:
		return false
	}
	*pos = max(0, min(*pos, count-1))
	return true
}

func (m *model) fileKey(key string) tea.Cmd {
	b := &m.browser
	if b.loading != nil {
		if key == "esc" && b.loading.create == "" {
			b.loading.cancel()
			b.loading = nil
			m.say("已取消读取目录", false)
		}
		return nil
	}
	if moveCursor(key, &b.cursor, len(b.items), m.rows()) {
		return nil
	}
	item, ok := b.selected()
	switch key {
	case "esc", "backspace", "left":
		if b.query != "" {
			b.filter("")
			return nil
		}
		if len(b.trail) > 0 {
			return m.list(b.trail[:len(b.trail)-1], false, "")
		}
		m.say("已在网盘根目录", false)
	case "r":
		m.say("", false)
		return m.list(b.trail, true, "")
	case "/":
		return m.edit(search, b.query)
	case "n":
		return m.edit(mkdir, "")
	case "u":
		return m.chooseLocal(true, quark.FileItem{})
	case "d":
		if !ok || item.IsDir() {
			m.say("请先选择要下载的文件", true)
			return nil
		}
		return m.chooseLocal(false, item)
	case "enter", "right", "p", "c":
		if !ok {
			return nil
		}
		if item.IsDir() && key != "c" {
			return m.list(append(b.trail, folder{item.FID, item.FileName}), false, "")
		}
		if key == "right" {
			return nil
		}
		if key == "enter" && !isMedia(item.FileName) {
			return m.chooseLocal(false, item)
		}
		if m.server == nil {
			m.page = service
			m.say("请先启动只读 WebDAV，然后回到文件页播放或复制地址", false)
			return nil
		}
		name := path.Join(b.dir(), item.FileName)
		if item.IsDir() {
			name += "/"
		}
		addr := m.server.url(name)
		if key == "c" {
			return copyURL(addr)
		}
		if !isMedia(item.FileName) {
			m.say("请选择音频或视频文件", true)
			return nil
		}
		return m.play(addr)
	case "m", "a":
		return m.exportPlaylist(key == "a")
	}
	return nil
}
