package tui

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/kuake/quarkdav/internal/dav"
)

// TestMain records the argument without opening the user's player.
func testPlayerPath(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe
}

func TestWindowsStartAndPlay(t *testing.T) {
	for _, id := range []int{potPlayer, vlc, mpv} {
		t.Run(playerNames[id], func(t *testing.T) {
			m, s := mouseFixture(t)
			const name = "电影 第2集 #1&2.mkv"
			s.CreateFile("0", name, []byte("first movie"))
			t.Setenv("QUARK_COOKIE", "__pus=pus-ticket-test-123; __puus=puus-ticket-test-123")
			drive(m, m.beginLogin(savedSession, ""))
			m.player = id
			m.playerPaths[id] = testPlayerPath(t)
			press(m, "4")
			if !strings.Contains(m.View(), "滚动缓存") {
				t.Fatal(m.View())
			}
			press(m, "2")
			m.settings.port = "0"
			press(m, "p")
			cmd := press(m, "enter")
			if cmd == nil || m.server == nil || m.buffer == nil || m.buffer.player != id {
				t.Fatal(m.View())
			}
			batch := cmd().(tea.BatchMsg)
			done := make(chan tea.Msg, 1)
			go func() { done <- batch[0]() }()
			defer func() {
				m.server.Close()
				<-done
			}()
			capture := filepath.Join(t.TempDir(), "arg")
			t.Setenv("QUARKDAV_TEST_PLAYER_CAPTURE", capture)
			drive(m, batch[1])
			if m.failed || !strings.Contains(m.notice, playerNames[id]) || m.buffer != nil || s.CDNGetCount() != 1 {
				t.Fatalf("handoff to %s failed: %s", playerNames[id], m.notice)
			}
			addr := capturedPlayerArg(t, capture)
			if addr != m.server.url("/"+name) {
				t.Fatalf("player argument = %q", addr)
			}
			req, err := http.NewRequestWithContext(m.ctx, http.MethodGet, addr, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Range", "bytes=6-10")
			// Even players using a generic HTTP library must reuse the prefix.
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != http.StatusPartialContent || string(data) != "movie" || s.CDNGetCount() != 1 {
				t.Fatalf("cache handoff: HTTP %d, %q, %v, %d CDN requests", res.StatusCode, data, err, s.CDNGetCount())
			}
		})
	}
}

func TestWindowsChangingPlayerCancelsPrebuffer(t *testing.T) {
	m, _ := prebufferFixture(t)
	m.playerPaths[vlc] = m.playerFile(potPlayer)
	done := press(m, "p")()
	press(m, "4")
	press(m, "right")
	if _, cmd := m.Update(done); cmd != nil || m.buffer != nil || m.player != vlc {
		t.Fatal("switching players did not cancel the old launch")
	}
}

func TestWindowsPlaybackTempFallback(t *testing.T) {
	m, _ := prebufferFixture(t)
	m.server.fs.Close()
	root := t.TempDir()
	blocked := filepath.Join(root, "blocked")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEMP", blocked)
	t.Setenv("TMP", blocked)
	t.Setenv("LOCALAPPDATA", root)
	if fs, err := dav.NewFileSystem(m.client, dav.Options{ReadOnly: true, TempDir: blocked}); err == nil {
		fs.Close()
		t.Fatal("ignored explicit invalid temporary directory")
	}
	fs, err := dav.NewFileSystem(m.client, dav.Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	m.server.fs = fs
	if err := fs.Prebuffer(m.ctx, m.browser.items[0], nil); err != nil {
		t.Fatal(err)
	}
	capture := filepath.Join(root, "arg")
	t.Setenv("QUARKDAV_TEST_PLAYER_CAPTURE", capture)
	drive(m, press(m, "a"))
	if m.failed {
		t.Fatal(m.notice)
	}
	dir := filepath.Join(root, "Temp", "Low", "quarkdav")
	if got := filepath.Dir(capturedPlayerArg(t, capture)); got != dir {
		t.Fatalf("playlist directory = %q, want %q", got, dir)
	}
	m.server.Close()
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("leftover temporary files: %v, %v", files, err)
	}
}

func TestWindowsPlaylistBrieflyLocked(t *testing.T) {
	m, _ := prebufferFixture(t)
	p, err := writePlaylist(m.server, t.TempDir(), "/", m.browser.items)
	if err != nil {
		t.Fatal(err)
	}
	m.server.playlists = map[string]playlist{"movie": p}
	// A player can still be reading the list without FILE_SHARE_DELETE.
	reader, err := os.Open(p.name)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	time.AfterFunc(40*time.Millisecond, func() { reader.Close() })
	m.server.Close()
	if _, err := os.Stat(p.name); !os.IsNotExist(err) {
		t.Fatalf("temporary playlist survived a short sharing conflict: %v", err)
	}
}
