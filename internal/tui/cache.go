package tui

import (
	"context"
	"errors"
	"os"
	"slices"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

type cacheBrowser struct {
	items       []cachedVideo
	cursor, top int
	loading     *cacheRequest
	readFailed  bool
	confirm     *cachedVideo
}

type cacheRequest struct{ focus string }
type cacheListMsg struct {
	request *cacheRequest
	items   []cachedVideo
	err     error
}

func (b *cacheBrowser) selected() (cachedVideo, bool) {
	if b.loading != nil || len(b.items) == 0 {
		return cachedVideo{}, false
	}
	return b.items[b.cursor], true
}

func (b *cacheBrowser) find(key string) int {
	return slices.IndexFunc(b.items, func(v cachedVideo) bool { return v.key == key })
}

// A scan started before a transfer or deletion finished may arrive last.
func (m *model) loadCache(focus string) tea.Cmd {
	b := &m.cache
	if focus == "" && len(b.items) > 0 {
		focus = b.items[b.cursor].key
	}
	req := &cacheRequest{focus: focus}
	b.loading = req
	store := newCacheStore(m.session)
	return func() tea.Msg {
		items, err := store.list()
		return cacheListMsg{req, items, err}
	}
}

func (m *model) handleCacheList(msg cacheListMsg) {
	b := &m.cache
	if b.loading != msg.request {
		return
	}
	b.loading, b.items, b.readFailed = nil, msg.items, msg.err != nil
	if i := b.find(msg.request.focus); i >= 0 {
		b.cursor = i
	} else {
		b.cursor = max(0, min(b.cursor, len(b.items)-1))
	}
}

func (m *model) cacheVideo(item quark.FileItem) tea.Cmd {
	if item.IsDir() || item.FID == "" || !isVideo(item.FileName) {
		m.say("请先选中要缓存的视频", true)
		return nil
	}
	if item.Size <= 0 {
		m.say("视频大小无效，请刷新后重试", true)
		return nil
	}
	if i := m.cache.find(cacheKey(item)); i >= 0 {
		if _, err := newCacheStore(m.session).path(m.cache.items[i]); err == nil {
			m.cache.cursor = i
			return m.goTo(caches)
		}
	}
	if m.job != nil {
		m.say("已有传输任务，按 x 可取消", true)
		return nil
	}
	return m.runTransfer(&transfer{kind: transferCache, item: item})
}

func (m *model) finishCache(t *transfer, err error) tea.Cmd {
	switch {
	case err == nil:
		m.say(t.item.FileName+" · 缓存完成，按 6 管理", false)
	case errors.Is(err, os.ErrExist):
		m.say(t.item.FileName+" · 已缓存，按 6 管理", false)
	case errors.Is(err, context.Canceled):
		m.say("已取消视频缓存", false)
		return nil
	case errors.Is(err, os.ErrInvalid):
		m.say("缓存目录中有冲突文件，请检查本地缓存目录", true)
		return nil
	default:
		m.downloadFailed("视频缓存失败，", err)
		return nil
	}
	return m.loadCache(cacheKey(t.item))
}

func (m *model) playCacheEntry(v cachedVideo) tea.Cmd {
	path, err := newCacheStore(m.session).path(v)
	if err != nil {
		m.say("本地视频已更改或无法读取，请重新选择", true)
		return m.loadCache("")
	}
	return m.playCachedVideo(path)
}

func (m *model) cachePageKey(key string) tea.Cmd {
	b := &m.cache
	if key == "r" {
		m.say("", false)
		return m.loadCache("")
	}
	v, ok := b.selected()
	if !ok || moveCursor(key, &b.cursor, len(b.items), m.rows()) {
		return nil
	}
	switch key {
	case "enter", "p":
		return m.playCacheEntry(v)
	case "d", "delete":
		// A background transfer can reorder the list during confirmation.
		b.confirm = &v
		m.say("", false)
	}
	return nil
}

func (m *model) confirmCacheRemoval(key string) tea.Cmd {
	switch key {
	case "esc", "n", "q":
		m.cache.confirm = nil
	case "y", "Y":
		v := *m.cache.confirm
		m.cache.confirm = nil
		if err := newCacheStore(m.session).remove(v); err != nil {
			m.say("删除失败，请检查文件是否已变更或正被占用", true)
		} else {
			m.say(v.name+" · 已删除本地缓存", false)
		}
		return m.loadCache("")
	}
	return nil
}
