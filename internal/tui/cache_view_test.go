package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

func TestCacheMousePlaybackAndRemoval(t *testing.T) {
	m, s := mouseFixture(t)
	s.CreateFile("0", "01.mp4", []byte("first"))
	s.CreateFile("0", "02.mp4", []byte("next"))
	drive(m, press(m, "enter"))
	defer m.client.Close()
	drive(m, clickLabel(t, m, "缓存到本地"))
	if m.failed || len(m.cache.items) != 1 || !strings.Contains(m.View(), "已缓存") {
		t.Fatal(m.View())
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m.player, m.playerPaths[vlc] = vlc, exe
	path, err := newCacheStore(m.session).path(m.cache.items[0])
	if err != nil {
		t.Fatal(err)
	}
	reads := s.CDNGetCount()
	for _, fromFiles := range []bool{true, false} {
		capture := filepath.Join(t.TempDir(), "argument")
		t.Setenv("QUARKDAV_TEST_PLAYER_CAPTURE", capture)
		if fromFiles {
			drive(m, press(m, "enter"))
		} else {
			drive(m, clickLabel(t, m, "6 缓存"))
			clickLabel(t, m, "01.mp4")
			drive(m, clickLabel(t, m, "01.mp4"))
		}
		if m.server != nil || m.failed || capturedPlayerArg(t, capture) != path || s.CDNGetCount() != reads {
			t.Fatalf("did not play locally: %s", m.View())
		}
	}

	drive(m, press(m, "2"))
	press(m, "down")
	done := press(m, "z")
	// Open a deletion dialog on the first movie before the transfer's
	// completion message changes the selection to the second one.
	drive(m, press(m, "6"))
	stale := press(m, "r")()
	drive(m, press(m, "r"))
	clickLabel(t, m, "01.mp4")
	clickLabel(t, m, "删除缓存")
	drive(m, done)
	press(m, "enter")
	press(m, "2")
	if m.page != caches || m.cache.confirm == nil || !strings.Contains(m.View(), "01.mp4") {
		t.Fatal(m.View())
	}
	drive(m, clickLabel(t, m, "确认删除"))
	m.Update(stale)
	if m.failed || len(m.cache.items) != 1 || m.cache.items[0].name != "02.mp4" {
		t.Fatal(m.View())
	}
}

func TestCachePageLayoutAndNavigation(t *testing.T) {
	m, _ := mouseFixture(t)
	m.auth = &login{kind: savedSession, cancel: func() {}, status: "验证中"}
	drive(m, clickLabel(t, m, "本地缓存"))
	if m.auth != nil || m.page != caches || !strings.Contains(m.View(), "暂无本地视频") {
		t.Fatal(m.View())
	}
	press(m, "tab")
	if m.page != account {
		t.Fatal("expected signed-out tab navigation to wrap")
	}
	drive(m, press(m, "shift+tab"))
	if m.page != caches {
		t.Fatal("offline cache page missing from navigation")
	}
	for i := range 55 {
		name := fmt.Sprintf("第%02d集 %s %02d.mkv", i, strings.Repeat("中文", 18), i)
		m.cache.items = append(m.cache.items, cachedVideo{name: name, size: 1 << 20, saved: time.Now()})
	}
	for _, width := range []int{40, 45, 46, 56, 57, 64, 80, 120} {
		for _, height := range []int{15, 19, 20, 24} {
			m.Update(tea.WindowSizeMsg{Width: width, Height: height})
			press(m, "home")
			view := ansi.Strip(m.View())
			if lipgloss.Width(view) > width || lipgloss.Height(view) != height || !strings.Contains(view, "55.0 MiB") {
				t.Fatal(view)
			}
			mouseAt(t, m, "删除缓存")
			mouseAt(t, m, "本地播放")
			row := mouseAt(t, m, "01.mkv")
			row.Button = tea.MouseButtonWheelDown
			m.Update(row)
			if m.cache.cursor != 3 || m.browser.cursor != 0 {
				t.Fatal("wheel changed wrong list")
			}
			press(m, "end")
			clickLabel(t, m, "全名")
			if m.fullName == nil || m.fullName.name != m.cache.items[54].name {
				t.Fatal(m.View())
			}
			press(m, "esc")
			press(m, "d")
			clickLabel(t, m, "取消")
			if m.cache.confirm != nil {
				t.Fatal(m.View())
			}
		}
	}
}
