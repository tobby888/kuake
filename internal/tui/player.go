package tui

import (
	"bufio"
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

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/pkg/quark"
)

const (
	potPlayer = iota
	infuse
	vlc
	mpv
)

var playerNames = []string{"PotPlayer", "Infuse", "VLC", "mpv"}

func isMedia(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".mkv", ".mp4", ".m4v", ".mov", ".avi", ".webm", ".m2ts", ".ts", ".mpg", ".mpeg", ".flv", ".wmv", ".rmvb", ".iso", ".vob", ".mts", ".3gp", ".m4a", ".mp3", ".aac", ".flac", ".wav", ".ogg", ".opus", ".wma", ".alac", ".ape":
		return true
	}
	return false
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

func (m *model) play(addr string) tea.Cmd {
	if m.scanning && m.playerFile(m.player) == "" {
		m.say("正在检测播放器，请稍后再试", false)
		return nil
	}
	return launchPlayer(m.player, m.playerFile(m.player), addr)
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
		if id == infuse {
			cmd := exec.Command("/usr/bin/open", "-a", target, "infuse://x-callback-url/play?"+url.Values{"url": {addr}}.Encode())
			cmd.Env = childEnvironment()
			err = cmd.Run()
		} else {
			err = launch(target, addr)
		}
		if err != nil {
			return notice{"播放器启动失败，请按 4 检查配置", true}
		}
		return notice{"已发送到 " + playerNames[id] + " · 开启认证时请在播放器内登录", false}
	}
}

var errEmptyList = errors.New("empty playlist")

func writePlaylist(s *server, localDir, remoteDir string, items []quark.FileItem) (string, error) {
	if err := os.MkdirAll(localDir, 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(localDir, "QuarkDAV-*.m3u8")
	if err != nil {
		return "", err
	}
	w := bufio.NewWriter(file)
	_, _ = fmt.Fprintln(w, "#EXTM3U")
	count := 0
	for _, item := range items {
		if item.IsDir() || !isMedia(item.FileName) || quark.ValidateName(item.FileName) != nil {
			continue
		}
		count++
		_, _ = fmt.Fprintf(w, "#EXTINF:-1,%s\n%s\n", clean(item.FileName), s.url(path.Join(remoteDir, item.FileName)))
	}
	err = w.Flush()
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if count == 0 {
		err = errEmptyList
	}
	if err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func (m *model) exportPlaylist(open bool) tea.Cmd {
	if m.server == nil {
		m.say("请按 3 启动 WebDAV，再导出播放列表", true)
		return nil
	}
	s, remoteDir, items := m.server, m.browser.dir(), m.browser.items
	id, exe := m.player, m.playerFile(m.player)
	if open && id == infuse {
		m.page = players
		m.say("请在 Infuse 添加 WebDAV 共享并收藏此文件夹", false)
		return nil
	}
	if open && exe == "" {
		m.page = players
		if m.scanning {
			m.say("正在检测播放器，请稍后再试", false)
		} else {
			m.say("请选择已检测到的播放器或按 e 指定程序", true)
		}
		return nil
	}
	localDir, err := filepath.Abs(filepath.Join(filepath.Dir(m.session), "playlists"))
	if err != nil {
		m.say("无法定位播放列表目录", true)
		return nil
	}
	return func() tea.Msg {
		name, err := writePlaylist(s, localDir, remoteDir, items)
		if err == errEmptyList {
			return notice{"当前列表没有可播放媒体", true}
		}
		if err != nil {
			return notice{"无法导出播放列表，请检查配置目录权限", true}
		}
		if open {
			return launchPlayer(id, exe, name)()
		}
		return notice{"已导出 " + name, false}
	}
}
