package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// Keep stable player IDs for path overrides. Only present native choices,
// including missing players so the user can point at a portable install.
func playersFor(osName string) []int {
	switch osName {
	case "windows":
		return []int{potPlayer, vlc, mpv}
	case "darwin":
		return []int{infuse, vlc, mpv}
	default:
		return []int{vlc, mpv}
	}
}

var localPlayers = playersFor(runtime.GOOS)

func playerExecutables(id int) []string {
	if runtime.GOOS == "windows" {
		switch id {
		case potPlayer:
			return []string{"PotPlayerMini64.exe", "PotPlayerMini.exe", "PotPlayer64.exe", "PotPlayer.exe"}
		case vlc:
			return []string{"vlc.exe"}
		case mpv:
			return []string{"mpv.exe"}
		}
	}
	switch id {
	case vlc:
		return []string{"vlc"}
	case mpv:
		return []string{"mpv"}
	}
	return nil
}

func executable(file string) bool {
	if !filepath.IsAbs(file) || (runtime.GOOS == "windows" && !strings.EqualFold(filepath.Ext(file), ".exe")) {
		return false
	}
	info, err := os.Stat(file)
	return err == nil && info.Mode().IsRegular() && (runtime.GOOS == "windows" || info.Mode()&0111 != 0)
}

func playerInDir(dir string, names []string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	for _, name := range names {
		if file := filepath.Join(dir, name); executable(file) {
			return file
		}
	}
	return ""
}

func resolvePlayerPath(id int, file string) string {
	if !slices.Contains(localPlayers, id) || !filepath.IsAbs(file) {
		return ""
	}
	file = filepath.Clean(file)
	if runtime.GOOS == "darwin" && (id == infuse || strings.EqualFold(filepath.Ext(file), ".app")) {
		return macPlayerPath(id, file)
	}
	if executable(file) {
		return file
	}
	return playerInDir(file, playerExecutables(id))
}

type detectedPlayers map[int]string

func detectPlayers() tea.Msg {
	found := platformPlayers()
	paths := make(detectedPlayers)
	for _, id := range localPlayers {
		if file := resolvePlayerPath(id, found[id]); file != "" {
			paths[id] = file
			continue
		}
		for _, name := range playerExecutables(id) {
			if file, err := exec.LookPath(name); err == nil && executable(file) {
				paths[id] = file
				break
			}
		}
	}
	return paths
}

func (m *model) scanPlayers() tea.Cmd {
	if m.scanning {
		return nil
	}
	m.scanning = true
	return detectPlayers
}

func (m *model) playerFile(id int) string {
	if path := m.playerPaths[id]; path != "" {
		return path
	}
	return m.detected[id]
}

func (m *model) applyDetection(paths detectedPlayers) {
	m.detected, m.scanning = paths, false
	if m.playerChosen {
		return
	}
	for _, id := range localPlayers {
		if m.playerFile(id) != "" {
			m.player = id
			return
		}
	}
	m.player = localPlayers[0]
}

func (m *model) setPlayerPath(raw string) {
	file := unquotePath(raw)
	if file == "" {
		m.playerPaths[m.player] = ""
		m.say("已恢复自动检测", false)
		return
	}
	resolved := resolvePlayerPath(m.player, file)
	if resolved == "" {
		m.say("未找到可用程序，请检查绝对路径或安装目录", true)
		return
	}
	m.playerPaths[m.player] = resolved
	m.say("已使用指定路径，本次运行有效", false)
}
