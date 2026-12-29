package tui

import (
	"bufio"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/pkg/quark"
)

const (
	potPlayer = iota
	infuse
	vlc
	mpv
)

var playerNames = []string{"PotPlayer", "Infuse", "VLC", "mpv"}

func isVideo(name string) bool {
	return dav.IsVideo(name) || strings.EqualFold(path.Ext(name), ".iso")
}

func isMedia(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mka", ".m4a", ".mp3", ".aac", ".flac", ".wav", ".ogg", ".opus", ".wma", ".alac", ".ape":
		return true
	}
	return isVideo(name)
}

func childEnvironment() []string {
	// Do not propagate temporary service credentials to child processes.
	env := []string{}
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		switch strings.ToUpper(key) {
		case "QUARK_COOKIE", "QUARKDAV_PASSWORD", "QUARKDAV_USER":
			continue
		}
		env = append(env, pair)
	}
	return env
}

func launch(app string, args ...string) error {
	cmd := exec.Command(app, args...)
	cmd.Env = childEnvironment()
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func openDocument(name string) error {
	switch runtime.GOOS {
	case "windows":
		return launch("rundll32.exe", "url.dll,FileProtocolHandler", name)
	case "darwin":
		return launch("open", name)
	default:
		return launch("xdg-open", name)
	}
}

func (m *model) playerKey(key string) tea.Cmd {
	switch key {
	case "left", "up", "right", "down":
		d := 1
		if key == "left" || key == "up" {
			d = -1
		}
		pos := slices.Index(localPlayers, m.player)
		m.player = localPlayers[(pos+d+len(localPlayers))%len(localPlayers)]
		m.playerChosen = true
		m.say("", false)
	case "e":
		m.playerChosen = true
		return m.edit(playerPath, m.playerPaths[m.player])
	case "r":
		m.say("", false)
		return m.scanPlayers()
	case "c":
		if m.server == nil {
			m.say("请按 3 启动 WebDAV", true)
			return nil
		}
		return copyURL(m.server.url("/"))
	case "enter":
		if m.server == nil {
			return m.goTo(service)
		}
		return m.goTo(files)
	}
	return nil
}

type videoBuffer struct {
	meter
	total      atomic.Int64
	server     *server
	item       quark.FileItem
	player     int
	file, addr string
	cancel     context.CancelFunc
}

type bufferReady struct {
	buffer *videoBuffer
	err    error
}

func usesVideoCache(id int) bool {
	return (runtime.GOOS == "windows" || id == infuse) && slices.Contains(localPlayers, id)
}

func (m *model) playCachedVideo(localPath string) tea.Cmd {
	file := m.playerFile(m.player)
	if m.scanning && file == "" {
		m.say("正在检测播放器，请稍后再试", false)
		return nil
	}
	// A pending WebDAV prebuffer must not launch another movie afterwards.
	m.cancelBuffer()
	return launchPlayer(m.player, file, localPath)
}

func (m *model) play(item quark.FileItem, addr string) tea.Cmd {
	file := m.playerFile(m.player)
	if m.scanning && file == "" {
		m.say("正在检测播放器，请稍后再试", false)
		return nil
	}
	if !usesVideoCache(m.player) || m.options.DisablePrefetch || item.Size <= 0 || !dav.IsVideo(item.FileName) ||
		m.server.fs == nil || resolvePlayerPath(m.player, file) == "" {
		return launchPlayer(m.player, file, addr)
	}
	m.cancelStaleBuffer()
	if m.buffer != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(m.ctx)
	b := &videoBuffer{server: m.server, item: item, player: m.player, file: file, addr: addr, cancel: cancel}
	m.startMeter(&b.meter)
	m.buffer = b
	m.say("", false)
	return func() tea.Msg {
		err := b.server.fs.Prebuffer(ctx, item, func(done, total int64) {
			b.total.Store(total)
			b.bytes.Store(done)
		})
		return bufferReady{b, err}
	}
}

func (m *model) cancelBuffer() {
	if m.buffer != nil {
		m.listBody = ""
		m.buffer.cancel()
		m.buffer = nil
	}
}

// A successful command can be queued while the user changes the selection.
func (m *model) cancelStaleBuffer() {
	b := m.buffer
	if b == nil {
		return
	}
	item, ok := m.browser.selected()
	if !ok || item.FID != b.item.FID || m.browser.loading != nil || m.server != b.server ||
		m.player != b.player || m.playerFile(b.player) != b.file || m.confirmQuit || m.ctx.Err() != nil {
		m.cancelBuffer()
	}
}

func (m *model) finishBuffer(v bufferReady) tea.Cmd {
	m.cancelStaleBuffer()
	if m.buffer == nil || m.buffer != v.buffer {
		return nil
	}
	m.cancelBuffer()
	// A missing or full temp volume still allows direct WebDAV streaming.
	// Report upstream failures before opening the player.
	var local *os.PathError
	if v.err != nil && !errors.As(v.err, &local) {
		m.downloadFailed("预缓存失败，", v.err)
		return nil
	}
	return launchPlayer(v.buffer.player, v.buffer.file, v.buffer.addr)
}

func infuseArgument(addr string) string {
	// Launch Services opens a local document directly with the chosen app.
	if filepath.IsAbs(addr) {
		return addr
	}
	return "infuse://x-callback-url/play?" + url.Values{"url": {addr}}.Encode()
}

// Send a local document to the selected Mac app, including when the app
// is already running. Standalone VLC/mpv executables still take a path.
func macOpenCommand(id int, target, addr string) *exec.Cmd {
	if id == infuse {
		addr = infuseArgument(addr)
	} else {
		if runtime.GOOS != "darwin" || !filepath.IsAbs(addr) || !isVideo(addr) {
			return nil
		}
		bundle := filepath.Join(filepath.Dir(target), "..", "..")
		if macPlayerPath(id, bundle) != target {
			return nil
		}
		target = bundle
	}
	cmd := exec.Command("/usr/bin/open", "-a", target, addr)
	cmd.Env = childEnvironment()
	return cmd
}

func launchPlayer(id int, file, addr string) tea.Cmd {
	return func() tea.Msg {
		if !slices.Contains(localPlayers, id) {
			return notice{"本机不支持该播放器，请按 4 重新选择", true}
		}
		target := resolvePlayerPath(id, file)
		if target == "" {
			return notice{"找不到 " + playerNames[id] + "，请按 4 后用 r 检测或 e 指定程序", true}
		}
		var err error
		if cmd := macOpenCommand(id, target, addr); cmd != nil {
			err = cmd.Run()
		} else {
			err = launch(target, addr)
		}
		if err != nil {
			return notice{"播放器启动失败，请按 4 检查配置", true}
		}
		if filepath.IsAbs(addr) && isVideo(addr) {
			return notice{"已用 " + playerNames[id] + " 打开本地缓存", false}
		}
		return notice{"已发送到 " + playerNames[id] + " · 开启认证时请在播放器内登录", false}
	}
}

var errEmptyList = errors.New("empty playlist")

type playlist struct {
	name string
	info os.FileInfo
}

func playlistItem(item quark.FileItem) bool {
	return !item.IsDir() && isMedia(item.FileName) && quark.ValidateName(item.FileName) == nil
}

// Reuse imports without keeping old directory listings in memory.
func playlistKey(remoteDir string, items []quark.FileItem) string {
	h := sha256.New()
	h.Write([]byte(remoteDir))
	for _, item := range items {
		if playlistItem(item) {
			h.Write([]byte{0})
			h.Write([]byte(item.FileName))
		}
	}
	return string(h.Sum(nil))
}

func writePlaylist(s *server, localDir, remoteDir string, items []quark.FileItem) (playlist, error) {
	if err := os.MkdirAll(localDir, 0700); err != nil {
		return playlist{}, err
	}
	file, err := os.CreateTemp(localDir, "QuarkDAV-*.m3u8")
	if err != nil {
		return playlist{}, err
	}
	w := bufio.NewWriter(file)
	_, _ = fmt.Fprintln(w, "#EXTM3U")
	count := 0
	for _, item := range items {
		if !playlistItem(item) {
			continue
		}
		count++
		_, _ = fmt.Fprintf(w, "#EXTINF:-1,%s\n%s\n", clean(item.FileName), s.url(path.Join(remoteDir, item.FileName)))
	}
	info, err := file.Stat()
	err = errors.Join(err, w.Flush(), file.Close())
	if count == 0 {
		err = errEmptyList
	}
	if err != nil {
		removeOwnedFile(file.Name(), info)
		return playlist{}, err
	}
	return playlist{file.Name(), info}, nil
}

func (m *model) exportPlaylist(open bool) tea.Cmd {
	if open && m.player == infuse {
		m.page = players
		m.say("在 Infuse 中添加 WebDAV 共享并收藏此文件夹", false)
		return nil
	}
	if m.server == nil {
		m.say("请按 3 启动 WebDAV，再导出播放列表", true)
		return nil
	}
	s, remoteDir, items := m.server, m.browser.dir(), m.browser.items
	id, exe := m.player, m.playerFile(m.player)
	if open && exe == "" {
		m.page = players
		if m.scanning {
			m.say("正在检测播放器，请稍后再试", false)
		} else {
			m.say("请选择已检测到的播放器或按 e 指定程序", true)
		}
		return nil
	}
	dir := filepath.Join(filepath.Dir(m.session), "playlists")
	if open {
		dir = os.TempDir()
		if s.fs != nil {
			dir = s.fs.TempDir()
		}
	}
	localDir, err := filepath.Abs(dir)
	if err != nil {
		m.say("无法定位播放列表目录", true)
		return nil
	}
	return func() tea.Msg {
		var key string
		if open {
			key = playlistKey(remoteDir, items)
			// Players can read the file asynchronously after launch. Keep
			// imports until this server stops, including during a second import.
			s.playlistMu.Lock()
			defer s.playlistMu.Unlock()
			if s.stopped {
				return notice{"WebDAV 已停止，请重新启动服务", true}
			}
			if p, ok := s.playlists[key]; ok {
				if current, err := os.Lstat(p.name); err == nil && os.SameFile(current, p.info) {
					return launchPlayer(id, exe, p.name)()
				}
			}
		}
		p, err := writePlaylist(s, localDir, remoteDir, items)
		if err == errEmptyList {
			return notice{"当前列表没有可播放媒体", true}
		}
		if err != nil {
			return notice{"无法写入播放列表，请检查目录权限和磁盘空间", true}
		}
		if !open {
			return notice{"已导出 " + p.name, false}
		}
		msg := launchPlayer(id, exe, p.name)()
		if result, ok := msg.(notice); ok && result.failed {
			removeOwnedFile(p.name, p.info)
			return msg
		}
		if s.playlists == nil {
			s.playlists = make(map[string]playlist)
		}
		s.playlists[key] = p
		return msg
	}
}
