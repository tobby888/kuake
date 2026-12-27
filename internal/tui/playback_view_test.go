package tui

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/kuake/quarkdav/pkg/quark"
)

func playbackView() *model {
	m := newModel(context.Background(), "", quark.Options{})
	m.width, m.height = 120, 30
	m.page, m.name = files, "小舟"
	m.client = quark.NewClient(nil, quark.Options{})
	m.server = &server{Server: &http.Server{Addr: "127.0.0.1:8080"}}
	m.server.speed = 6 << 20
	m.player = infuse
	m.playerPaths[m.player] = "/Applications/Infuse.app"
	m.browser = browser{loaded: true, trail: []folder{{"1", "影视"}, {"2", "周末放映室"}}}
	for i := 1; i <= 100; i++ {
		m.browser.all = append(m.browser.all, quark.FileItem{FID: fmt.Sprint(i), FileName: fmt.Sprintf("深海行记 · Ocean Stories S01E%02d [4K HDR].mkv", i), Size: 1487123456 + int64(i*13241101), UpdatedAt: 1777777777})
	}
	m.browser.filter("")
	return m
}

func BenchmarkPlaybackView(b *testing.B) {
	m := playbackView()
	defer m.client.Close()
	m.buffer = &videoBuffer{item: m.browser.items[0]}
	m.buffer.total.Store(8 << 20)
	m.buffer.cancel = func() {}
	m.buffer.file, m.buffer.server = m.playerFile(m.player), m.server
	m.View()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.buffer.bytes.Store(int64(i%8192) * 1024)
		m.Update(tick(time.UnixMilli(int64(i) * 50)))
		m.View()
	}
}

func TestVideoFilterOrderAndSelection(t *testing.T) {
	m, s := mouseFixture(t)
	for _, name := range []string{"S01E10.mkv", "S01E2.MKV", "S01E01.mp4", "S01E2.srt", "S01E2.mp3", "S02E1.mk3d", "S01E999999999999999999999999.mp4"} {
		s.CreateFile("0", name, nil)
	}
	s.CreateFolder("0", "trailers.mp4")
	drive(m, press(m, "enter"))
	press(m, "v")
	want := []string{"S01E01.mp4", "S01E2.MKV", "S01E10.mkv", "S01E999999999999999999999999.mp4", "S02E1.mk3d"}
	if len(m.browser.items) != len(want) {
		t.Fatal(m.View())
	}
	for i, name := range want {
		if got := m.browser.items[i].FileName; got != name {
			t.Errorf("row %d = %s, want %s", i, got, name)
		}
	}
	press(m, "down")
	press(m, "/")
	press(m, "s01")
	press(m, "enter")
	drive(m, press(m, "r"))
	if len(m.browser.items) != 4 {
		t.Fatal(m.View())
	}
	press(m, "esc")
	if item, _ := m.browser.selected(); len(m.browser.items) != 8 || item.FileName != "S01E2.MKV" {
		t.Fatal(m.View())
	}
}

func TestStartForPlayback(t *testing.T) {
	m, s := mouseFixture(t)
	s.CreateFile("0", "电影.mp4", []byte("movie"))
	drive(m, press(m, "enter"))
	m.player = vlc
	m.playerPaths[vlc] = "/test/player"
	m.settings.port = "0"
	press(m, "p")
	if m.page != service || m.server != nil || !strings.Contains(m.View(), "启动并播放") || !strings.Contains(m.View(), "电影.mp4") {
		t.Fatal(m.View())
	}
	press(m, "esc")
	if m.page != files || m.server != nil {
		t.Fatal(m.View())
	}
	press(m, "enter")
	cmd := press(m, "enter")
	if m.server == nil || m.page != files || cmd == nil {
		t.Fatal(m.View())
	}
	commands := cmd().(tea.BatchMsg)
	if len(commands) != 2 {
		t.Fatal("expected a server and a player command")
	}
	// Only run the server, never launch the configured application.
	done := make(chan tea.Msg, 1)
	go func() { done <- commands[0]() }()
	press(m, "3")
	press(m, "s")
	select {
	case <-done:
	case <-m.ctx.Done():
		t.Fatal("server did not stop")
	}
}

func TestPlaybackViewResizeAndMeter(t *testing.T) {
	m := playbackView()
	defer m.client.Close()
	m.job = &transfer{item: m.browser.items[0]}
	m.job.item.Size = 16 << 20
	for _, wh := range [][2]int{{120, 30}, {80, 24}, {40, 15}} {
		w, h := wh[0], wh[1]
		m.Update(tea.WindowSizeMsg{Width: w, Height: h})
		m.job.bytes.Store(4 << 20)
		m.Update(tick(time.Now()))
		view := ansi.Strip(m.View())
		if lipgloss.Width(view) > w || lipgloss.Height(view) != h || !strings.Contains(view, "S01E01 [4K HDR].mkv") || !strings.Contains(view, "上传") || !strings.Contains(view, "取消") {
			t.Fatal(view)
		}
		if (w >= 104) != strings.Contains(view, "视频详情") {
			t.Fatal(view)
		}
		m.job.bytes.Store(16 << 20)
		m.Update(tick(time.Now()))
		if got := m.View(); !strings.Contains(got, "100.0%") {
			t.Fatal("stale meter", got)
		}
	}
	clickLabel(t, m, "视频")
	if !m.browser.videosOnly || !strings.Contains(m.View(), "仅视频") {
		t.Fatal(m.View())
	}
	press(m, "down")
	if !strings.Contains(ansi.Strip(m.View()), "› ▶ 深海行记 · O…S01E02") {
		t.Fatal("stale selection", m.View())
	}
}

func TestFileLabelKeepsEnd(t *testing.T) {
	name := strings.Repeat("水下探险", 10) + "第03集.mkv"
	for width := 20; width < 60; width++ {
		got := fileLabel(name, width)
		if lipgloss.Width(got) > width || !strings.HasSuffix(got, "第03集.mkv") {
			t.Fatalf("width %d, label %q", width, got)
		}
	}
}

func TestVideoFilterSharesUnchangedItems(t *testing.T) {
	m := playbackView()
	defer m.client.Close()
	press(m, "v")
	if &m.browser.items[0] != &m.browser.all[0] {
		t.Fatal("an all-video directory was copied")
	}
	m.browser.all[1].FileName = "subtitle.srt"
	m.browser.filter("")
	if m.browser.items[1].FID != "3" || m.browser.all[1].FID != "2" {
		t.Fatal("filter overwrote the original listing")
	}
}
