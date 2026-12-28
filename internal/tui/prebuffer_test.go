//go:build darwin || windows

package tui

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/kuake/quarkdav/internal/dav"
	"github.com/kuake/quarkdav/internal/testquark"
)

func prebufferFixture(t *testing.T) (*model, *testquark.Server) {
	t.Helper()
	m, s := mouseFixture(t)
	s.CreateFile("0", "01.mkv", []byte("first movie"))
	s.CreateFile("0", "02.mp4", []byte("next movie"))
	s.CreateFile("0", "03.mp3", []byte("audio"))
	t.Setenv("QUARK_COOKIE", "__pus=pus-ticket-test-123; __puus=puus-ticket-test-123")
	drive(m, m.beginLogin(savedSession, ""))
	fs, err := dav.NewFileSystem(m.client, dav.Options{ReadOnly: true, TempDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	m.server = &server{Server: &http.Server{Addr: "127.0.0.1:8080"}, fs: fs}
	t.Cleanup(func() { fs.Close() })
	m.playerPaths[m.player] = testPlayerPath(t)
	return m, s
}

func TestPrebufferBeforeLaunch(t *testing.T) {
	m, s := prebufferFixture(t)
	cmd := press(m, "p")
	if cmd == nil || m.buffer == nil || !strings.Contains(m.View(), "预缓存") {
		t.Fatal(m.View())
	}
	if press(m, "p") != nil {
		t.Fatal("duplicate key press restarted playback")
	}
	done := cmd()
	if s.CDNGetCount() == 0 || m.buffer.bytes.Load() != int64(len("first movie")) {
		t.Fatal("playback did not fill the cache")
	}
	_, launch := m.Update(done)
	if launch == nil || m.buffer != nil {
		t.Fatal(m.View())
	}
	// Never execute a player command in these tests.
	if _, again := m.Update(done); again != nil {
		t.Fatal("duplicate completion started the player")
	}

	before := s.CDNGetCount()
	req := httptest.NewRequest(http.MethodGet, "/01.mkv", nil)
	req.RemoteAddr = "127.0.0.1:50001"
	req.Header.Set("Range", "bytes=6-10")
	res := httptest.NewRecorder()
	dav.NewHandler(m.server.fs, dav.ServerOptions{}).ServeHTTP(res, req)
	if res.Code != http.StatusPartialContent || res.Body.String() != "movie" || s.CDNGetCount() != before {
		t.Fatal("WebDAV did not reuse the prebuffer after handoff")
	}
}

func TestClearVideoCache(t *testing.T) {
	m, s := prebufferFixture(t)
	done := press(m, "p")()
	if !strings.Contains(m.View(), "11 B") || !strings.Contains(m.View(), "视频缓存") {
		t.Fatal(m.View())
	}
	clickLabel(t, m, "清除缓存")
	if _, cmd := m.Update(done); cmd != nil || m.buffer != nil || m.server.fs.VideoCacheSize() != 0 {
		t.Fatal("cleared prebuffer started playback or retained data")
	}
	gets := s.CDNGetCount()
	ready := press(m, "p")()
	if _, cmd := m.Update(ready); cmd == nil || s.CDNGetCount() <= gets {
		t.Fatal("could not cache the same video again")
	}
	press(m, "3")
	m.width, m.height = 40, 15
	if !strings.Contains(m.View(), "清除缓存") || !strings.Contains(m.View(), "11 B") {
		t.Fatal(m.View())
	}
	press(m, "b")
	if m.server.fs.VideoCacheSize() != 0 || !strings.Contains(m.notice, "已清除") {
		t.Fatal(m.View())
	}
}

func TestPrebufferStaleResult(t *testing.T) {
	m, _ := prebufferFixture(t)
	start := press(m, "enter")
	if start == nil || m.buffer == nil {
		t.Fatal("enter did not start buffering")
	}
	first := start()
	press(m, "x")
	if _, launch := m.Update(first); launch != nil || m.buffer != nil {
		t.Fatal("canceled completion started playback")
	}
	clickLabel(t, m, "01.mkv")
	cmd := clickLabel(t, m, "01.mkv")
	if cmd == nil || m.buffer == nil {
		t.Fatal("double click did not start buffering")
	}
	old := cmd()
	press(m, "down")
	next := press(m, "p")
	if _, launch := m.Update(old); launch != nil || m.buffer == nil || next == nil {
		t.Fatal("stale completion replaced the new request")
	}
	ready := next()
	press(m, "3")
	press(m, "s")
	if _, launch := m.Update(ready); launch != nil || m.buffer != nil {
		t.Fatal("stopped server launched the player")
	}
}

func TestPrebufferCanceledOrFailed(t *testing.T) {
	m, s := prebufferFixture(t)
	cmd := press(m, "p")
	if cmd == nil || m.buffer == nil {
		t.Fatal(m.View())
	}
	clickLabel(t, m, "取消")
	if _, launch := m.Update(cmd()); launch != nil || m.buffer != nil || s.DownloadRequestCount() != 0 {
		t.Fatal("canceled command fetched the movie or launched the player")
	}
	cmd = press(m, "p")
	if cmd == nil || m.buffer == nil {
		t.Fatal(m.View())
	}
	m.server.fs.Close()
	if _, launch := m.Update(cmd()); launch != nil || m.buffer != nil || !strings.Contains(m.notice, "预缓存失败") {
		t.Fatal("failed prebuffer was not reported")
	}
}

func TestPrebufferSkipsOtherActions(t *testing.T) {
	m, s := prebufferFixture(t)
	check := func(key string) {
		t.Helper()
		if cmd := press(m, key); cmd == nil || m.buffer != nil || s.DownloadRequestCount() != 0 {
			t.Fatalf("unexpected prebuffer for %s", key)
		}
	}
	check("c")
	m.options.DisablePrefetch = true
	check("p")
	m.options.DisablePrefetch = false
	m.browser.cursor = 2
	check("enter")
	m.browser.cursor = 0
	if m.player == infuse {
		m.player = vlc
		check("p")
		m.player = infuse
	}
	m.browser.items[0].Size = 0
	check("p")
	m.browser.items[0].Size = 1
	m.playerPaths[m.player] = ""
	check("p")
}

func TestPlayerStreamsWhenTempDirDisappears(t *testing.T) {
	m, s := prebufferFixture(t)
	data := strings.Repeat("movie", 256<<10)
	s.CreateFile("0", "00.mkv", []byte(data))
	drive(m, press(m, "r"))
	press(m, "home")
	m.server.fs.Close()
	dir := t.TempDir()
	fs, err := dav.NewFileSystem(m.client, dav.Options{ReadOnly: true, TempDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	m.server.fs = fs
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	done := press(m, "p")()
	if _, launch := m.Update(done); launch == nil || m.buffer != nil || fs.VideoCacheSize() != 0 {
		t.Fatal("unavailable cache blocked streaming")
	}
	req := httptest.NewRequest(http.MethodGet, "/00.mkv", nil)
	req.Header.Set("User-Agent", playerNames[m.player]+"/8")
	req.RemoteAddr = "127.0.0.1:50001"
	res := httptest.NewRecorder()
	dav.NewHandler(fs, dav.ServerOptions{}).ServeHTTP(res, req)
	if res.Code != http.StatusOK || res.Body.String() != data {
		t.Fatalf("uncached GET: HTTP %d, %d bytes", res.Code, res.Body.Len())
	}
}
