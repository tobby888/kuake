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
	videosOnly  bool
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
	selected, _ := b.selected()
	b.cursor, b.top, b.query = 0, 0, q
	b.items = b.all
	if q != "" || b.videosOnly {
		b.items = nil
		lower := strings.ToLower(q)
		for i, item := range b.all {
			if b.videosOnly && (item.IsDir() || !isVideo(item.FileName)) {
				continue
			}
			if lower == "" || strings.Contains(strings.ToLower(item.FileName), lower) {
				// Share an unbroken prefix (often the entire video folder).
				// Cap its capacity so a gap forces append onto private storage.
				if i == len(b.items) {
					b.items = b.all[: i+1 : i+1]
				} else {
					b.items = append(b.items, item)
				}
			}
		}
	}
	b.focus(selected.FID)
}

func (b *browser) focus(fid string) {
	if fid == "" {
		return
	}
	for i, item := range b.items {
		if item.FID == fid {
			b.cursor = i
			return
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
	videosOnly   bool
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
		req.videosOnly = b.videosOnly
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
			return nameLess(a.FileName, b.FileName)
		})
		return listMsg{request: req, items: items, err: err}
	}
}

// Compare digit runs by magnitude so episode 2 precedes 10, even for
// numbers longer than a machine word.
func nameLess(a, b string) bool {
	digits := func(s string) int {
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return i
	}
	for len(a) > 0 && len(b) > 0 {
		i, j := digits(a), digits(b)
		if i > 0 && j > 0 {
			x, y := strings.TrimLeft(a[:i], "0"), strings.TrimLeft(b[:j], "0")
			if len(x) != len(y) {
				return len(x) < len(y)
			}
			if x != y {
				return x < y
			}
			if i != j {
				return i < j
			}
			a, b = a[i:], b[j:]
			continue
		}
		if a[0] != b[0] {
			return a[0] < b[0]
		}
		a, b = a[1:], b[1:]
	}
	return len(a) < len(b)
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
	*b = browser{all: v.items, trail: v.request.trail, loaded: true, videosOnly: v.request.videosOnly}
	b.filter(v.request.query)
	b.focus(v.request.focus)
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
		if b.query != "" || b.videosOnly {
			b.videosOnly = false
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
	case "v":
		m.say("", false)
		b.videosOnly = !b.videosOnly
		b.filter(b.query)
	case "n":
		return m.edit(mkdir, "")
	case "u":
		return m.chooseLocal(true, quark.FileItem{})
	case "z":
		return m.cacheVideo(item)
	case "s":
		if !m.client.IsOAuth() {
			m.say("创建分享链接需官方 OAuth，请按 1 再按 o 登录", true)
			return nil
		}
		if !ok || item.FID == "" {
			m.say("请先选择要分享的文件或文件夹", true)
			return nil
		}
		m.say("", false)
		m.outgoing = &shareDialog{item: item}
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
		if key != "c" && !isMedia(item.FileName) {
			if key == "enter" {
				return m.chooseLocal(false, item)
			}
			m.say("请选择音频或视频文件", true)
			return nil
		}
		if key != "c" && isVideo(item.FileName) {
			if i := m.cache.find(cacheKey(item)); i >= 0 {
				return m.playCacheEntry(m.cache.items[i])
			}
		}
		if m.server == nil {
			switch {
			case key == "c":
				m.page = service
				m.say("启动 WebDAV 后，在文件页按 c 复制地址", false)
			case m.playerFile(m.player) == "":
				m.page = players
				m.say("请先选择可用播放器，或按 e 指定程序路径", true)
			default:
				m.page, m.playAfterStart = service, item.FID
				m.say("", false)
			}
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
		return m.play(item, addr)
	case "m", "a":
		return m.exportPlaylist(key == "a")
	}
	return nil
}
