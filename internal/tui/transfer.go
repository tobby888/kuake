package tui

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

type picker struct {
	upload      bool
	item        quark.FileItem
	dir         string
	entries     []os.DirEntry
	cursor, top int
	loading     bool
}
type localMsg struct {
	picker  *picker
	dir     string
	entries []os.DirEntry
	file    os.FileInfo
	err     error
}

func (m *model) chooseLocal(upload bool, item quark.FileItem) tea.Cmd {
	if m.job != nil {
		m.say("已有传输任务，按 x 可取消", true)
		return nil
	}
	dir := m.localDir
	if dir == "" {
		dir, _ = os.UserHomeDir()
		if !upload {
			sub := filepath.Join(dir, "Downloads")
			if info, err := os.Stat(sub); err == nil && info.IsDir() {
				dir = sub
			}
		}
	}
	m.picker = &picker{upload: upload, item: item}
	return m.openLocal(dir)
}

func (m *model) openLocal(name string) tea.Cmd {
	p := m.picker
	p.loading = true
	m.say("", false)
	return func() tea.Msg {
		result := localMsg{picker: p}
		dir, err := filepath.Abs(name)
		if err != nil {
			result.err = err
			return result
		}
		info, err := os.Stat(dir)
		if err != nil {
			result.err = err
			return result
		}
		result.dir = dir
		if !info.IsDir() {
			result.file = info
			return result
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			result.err = err
			return result
		}
		for _, e := range entries {
			if e.IsDir() || (p.upload && e.Type().IsRegular()) {
				result.entries = append(result.entries, e)
			}
		}
		sort.SliceStable(result.entries, func(i, j int) bool {
			return result.entries[i].IsDir() && !result.entries[j].IsDir()
		})
		return result
	}
}

func (m *model) handleLocal(v localMsg) {
	p := m.picker
	if p != v.picker {
		return
	}
	p.loading = false
	if v.err != nil {
		m.say(reason(v.err), true)
		return
	}
	if v.file != nil {
		if !p.upload || !v.file.Mode().IsRegular() {
			m.say("请选择有效的目录", true)
			return
		}
		p.item = quark.FileItem{FileName: v.file.Name(), Size: v.file.Size()}
		p.dir = filepath.Dir(v.dir)
		// Explicit confirmation before sending a local file to the drive.
		return
	}
	prev := filepath.Base(p.dir)
	p.dir, p.entries, p.cursor, p.top = v.dir, v.entries, 0, 0
	for i, e := range p.entries {
		if e.Name() == prev {
			p.cursor = i
			break
		}
	}
}

func (m *model) pickerKey(key string) tea.Cmd {
	p := m.picker
	if p.upload && p.item.FileName != "" {
		switch key {
		case "y", "enter":
			return m.startTransfer()
		case "esc", "n":
			p.item = quark.FileItem{}
			return m.openLocal(p.dir)
		}
		return nil
	}
	if key == "esc" {
		m.picker = nil
		m.say("", false)
		return nil
	}
	if p.loading || moveCursor(key, &p.cursor, len(p.entries), m.rows()) {
		return nil
	}
	switch key {
	case "i":
		return m.edit(localPath, "")
	case "backspace", "left":
		return m.openLocal(filepath.Dir(p.dir))
	case "enter", "right":
		if len(p.entries) > 0 {
			return m.openLocal(filepath.Join(p.dir, p.entries[p.cursor].Name()))
		}
	case " ":
		if !p.upload && p.dir != "" {
			return m.startTransfer()
		}
	}
	return nil
}

type speedSample struct {
	at    time.Time
	bytes int64
}

type meter struct {
	bytes        atomic.Int64
	shown, speed int64
	samples      []speedSample
}

func (s *meter) updateSpeed(now time.Time) {
	n := s.bytes.Load()
	// Ease bursts over several frames without predicting unwritten bytes.
	s.shown += (n - s.shown + 2) / 3
	if len(s.samples) > 0 {
		last := s.samples[len(s.samples)-1]
		if now.Sub(last.at) < 200*time.Millisecond {
			return
		}
		if n == last.bytes {
			s.shown = n
		}
	}
	// Use actual writes over the last two seconds, independent of frame rate.
	for len(s.samples) > 1 && now.Sub(s.samples[1].at) >= 2*time.Second {
		s.samples = s.samples[1:]
	}
	s.samples = append(s.samples, speedSample{now, n})
	first := s.samples[0]
	if elapsed := now.Sub(first.at); elapsed > 0 {
		s.speed = int64(float64(n-first.bytes) / elapsed.Seconds())
	}
}

type transferKind int

const (
	transferDownload transferKind = iota
	transferUpload
	transferCache
)

type transfer struct {
	meter
	item          quark.FileItem
	kind          transferKind
	parent, local string
	cancel        context.CancelFunc
	done          chan struct{}
}
type doneMsg struct {
	job *transfer
	err error
}

func (m *model) startTransfer() tea.Cmd {
	p := m.picker
	if m.job != nil || p.dir == "" {
		return nil
	}
	name := p.item.FileName
	if !safeTransferName(name) {
		m.say("文件名无法安全地用于传输", true)
		return nil
	}
	t := &transfer{item: p.item, local: filepath.Join(p.dir, name), parent: folderID(m.browser.trail)}
	if p.upload {
		t.kind = transferUpload
	}
	m.picker, m.localDir = nil, p.dir
	return m.runTransfer(t)
}

func (m *model) runTransfer(t *transfer) tea.Cmd {
	ctx, cancel := context.WithCancel(m.ctx)
	t.cancel, t.done = cancel, make(chan struct{})
	m.startMeter(&t.meter)
	m.job = t
	m.say("", false)
	result := make(chan doneMsg, 1)
	c, session := m.client, m.session
	go func() {
		defer close(t.done)
		defer cancel()
		var err error
		switch t.kind {
		case transferUpload:
			err = t.send(ctx, c)
		case transferCache:
			err = newCacheStore(session).save(ctx, c, t)
		default:
			err = t.download(ctx, c)
		}
		result <- doneMsg{t, err}
	}()
	return func() tea.Msg { return <-result }
}

func safeTransferName(name string) bool {
	if runtime.GOOS == "windows" {
		// Check the stem separately: whether a device name like NUL.txt is
		// rejected by IsLocal varies between Windows versions.
		stem, _, _ := strings.Cut(name, ".")
		stem = strings.TrimRight(stem, " ")
		if strings.ContainsAny(name, `<>:"|?*`) || strings.TrimRight(name, " .") != name || (stem != "" && !filepath.IsLocal(stem)) {
			return false
		}
	}
	return quark.ValidateName(name) == nil && filepath.IsLocal(name) && filepath.Base(name) == name
}

func (m *model) finishTransfer(v doneMsg) tea.Cmd {
	t := v.job
	if m.job != t {
		return nil
	}
	m.job = nil
	if t.kind == transferCache {
		return m.finishCache(t, v.err)
	}
	if v.err != nil {
		if t.kind == transferUpload {
			m.say(reason(v.err), true)
		} else {
			m.downloadFailed("", v.err)
		}
		return nil
	}
	if t.kind == transferDownload {
		m.say("已下载到 "+t.local, false)
		return nil
	}
	m.say("上传完成 · "+t.item.FileName, false)
	if folderID(m.browser.trail) == t.parent && m.browser.loading == nil {
		return m.list(m.browser.trail, true, "")
	}
	return nil
}

func (t *transfer) send(ctx context.Context, c *quark.Client) error {
	c.InvalidateCache()
	items, err := c.ListDir(ctx, t.parent)
	if err != nil {
		return err
	}
	for _, item := range items {
		if item.FileName == t.item.FileName {
			return quark.ErrConflict
		}
	}
	_, err = c.UploadLocalFileWithProgress(ctx, t.parent, t.item.FileName, t.local, time.Time{}, func(n int64) { t.bytes.Add(n) })
	// Instant uploads skip the per-part callbacks.
	if err == nil && t.bytes.Load() == 0 {
		t.bytes.Store(t.item.Size)
	}
	return err
}

func (t *transfer) Write(p []byte) (int, error) {
	t.bytes.Add(int64(len(p)))
	return len(p), nil
}

var errChecksum = errors.New("invalid download checksum")

func (t *transfer) download(ctx context.Context, c *quark.Client) error {
	if t.item.Size < 0 {
		return io.ErrUnexpectedEOF
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := os.Lstat(t.local); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	src, err := c.OpenReader(ctx, t.item.FID, t.item.Size)
	if err != nil {
		return err
	}
	defer src.Close()
	// Never expose unverified data at the destination. Another application
	// might create that path after our initial check, even during cancellation.
	out, err := os.CreateTemp(filepath.Dir(t.local), ".quarkdav-*.part")
	if err != nil {
		return err
	}
	owned, err := out.Stat()
	if err != nil {
		_ = out.Close()
		return err
	}
	defer func() {
		_ = out.Close()
		removeOwnedFile(out.Name(), owned)
	}()
	var digest hash.Hash
	want := t.item.MD5
	if want != "" {
		digest = md5.New()
	} else if t.item.SHA1 != "" {
		digest = sha1.New()
		want = t.item.SHA1
	}
	var dst io.Writer = io.MultiWriter(out, t)
	if digest != nil {
		dst = io.MultiWriter(out, digest, t)
	}
	n, err := io.CopyBuffer(dst, src, make([]byte, 256<<10))
	if err != nil {
		return err
	}
	if n != t.item.Size {
		return io.ErrUnexpectedEOF
	}
	if digest != nil && !strings.EqualFold(want, hex.EncodeToString(digest.Sum(nil))) {
		return errChecksum
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := os.Lstat(out.Name())
	if err != nil {
		return err
	}
	if !os.SameFile(owned, current) {
		return os.ErrExist
	}
	return publishDownload(ctx, out.Name(), t.local)
}

func removeOwnedFile(path string, owned os.FileInfo) error {
	current, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(owned, current) {
		return nil
	}
	return os.Remove(path)
}
