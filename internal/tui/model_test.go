package tui

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/kuake/quarkdav/internal/testquark"
	"github.com/kuake/quarkdav/pkg/quark"
)

func uiFixture(t *testing.T) (*model, *testquark.Server) {
	t.Helper()
	for _, name := range []string{"QUARK_COOKIE", "QUARKDAV_USER", "QUARKDAV_PASSWORD"} {
		t.Setenv(name, "")
	}
	s := testquark.New(t)
	s.SetPollSequence(2000000)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	m := newModel(ctx, filepath.Join(t.TempDir(), "session.json"), quark.Options{DriveBaseURL: s.URL, PanBaseURL: s.URL, AuthBaseURL: s.URL, AllowInsecure: true})
	t.Cleanup(func() {
		m.cancelLogin()
		if m.server != nil {
			m.server.Close()
		}
	})
	return m, s
}

func press(m *model, key string) tea.Cmd {
	msg := tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)}
	switch key {
	case "enter":
		msg.Type = tea.KeyEnter
	case "esc":
		msg.Type = tea.KeyEsc
	case "left":
		msg.Type = tea.KeyLeft
	case "right":
		msg.Type = tea.KeyRight
	}
	_, cmd := m.Update(msg)
	return cmd
}
func drive(m *model, cmd tea.Cmd) {
	for cmd != nil {
		_, cmd = m.Update(cmd())
	}
}

func TestLoginBrowseAndNewFolder(t *testing.T) {
	m, s := uiFixture(t)
	dir := s.CreateFolder("0", "视频")
	s.CreateFile(dir, "第一集 MKV.mkv", []byte("123"))
	s.CreateFile(dir, "字幕.srt", []byte("sub"))
	s.CreateFile("0", "readme.txt", []byte("hi"))
	cmd := press(m, "enter")
	qr := cmd().(authMsg)
	if qr.qr == "" {
		t.Fatal("missing QR")
	}
	m.height = 60
	_, cmd = m.Update(qr)
	if !strings.Contains(m.View(), "扫码") || strings.Contains(m.View(), qr.qr) {
		t.Fatal("unsafe QR view")
	}
	drive(m, cmd)
	if m.client == nil || m.page != files || !m.browser.loaded {
		t.Fatal(m.View())
	}
	if _, err := quark.LoadSession(m.session); err != nil {
		t.Fatal(err)
	}
	drive(m, press(m, "enter"))
	if m.browser.dir() != "/视频" || len(m.browser.items) != 2 {
		t.Fatal(m.View())
	}
	press(m, "/")
	press(m, "MKV")
	press(m, "enter")
	if len(m.browser.items) != 1 || m.browser.items[0].Size != 3 {
		t.Fatal(m.View())
	}
	press(m, "esc")
	press(m, "n")
	press(m, "新目录")
	drive(m, press(m, "enter"))
	if got, ok := m.browser.selected(); !ok || got.FileName != "新目录" {
		t.Fatal(m.View())
	}
	drive(m, press(m, "left"))
	if m.browser.dir() != "/" {
		t.Fatal(m.View())
	}
	press(m, "1")
	drive(m, press(m, "r"))
	if m.page != files {
		t.Fatal(m.View())
	}
}

func TestInputMaskAndCancellation(t *testing.T) {
	m, _ := uiFixture(t)
	cmd := press(m, "enter")
	qr := cmd().(authMsg)
	press(m, "esc")
	m.Update(qr)
	if m.auth != nil || m.client != nil {
		t.Fatal("canceled login revived")
	}
	press(m, "c")
	const secret = "__pus=pus-ticket-test-123; __puus=puus-ticket-test-123"
	press(m, secret)
	if strings.Contains(m.View(), "ticket") {
		t.Fatal("visible cookie")
	}
	drive(m, press(m, "enter"))
	if m.client == nil || m.page != files || m.input.Value() != "" {
		t.Fatal(m.View())
	}
	press(m, "3")
	press(m, "p")
	press(m, "exampleSecret")
	if strings.Contains(m.View(), "exampleSecret") {
		t.Fatal("visible password input")
	}
	press(m, "enter")
	if strings.Contains(m.View(), "exampleSecret") {
		t.Fatal("visible password")
	}
	press(m, "enter")
	if !m.failed || m.server != nil {
		t.Fatal("allowed incomplete credentials")
	}
	m.settings.hosts = []string{"127.0.0.1", "192.168.1.1"}
	m.settings.password = ""
	press(m, "h")
	press(m, "enter")
	if !m.failed || m.server != nil || !strings.Contains(m.notice, "密码") {
		t.Fatal(m.View())
	}
}

func TestTUIReadOnlyWebDAVAndPlaylist(t *testing.T) {
	m, s := uiFixture(t)
	const envCookie = "__pus=pus-ticket-test-123; __puus=puus-ticket-test-123"
	t.Setenv("QUARK_COOKIE", envCookie)
	s.CreateFile("0", "01 # % 中文.MKV", []byte("12345"))
	s.CreateFile("0", "lyrics.srt", nil)
	s.CreateFolder("0", "directory.mp4")
	drive(m, m.beginLogin(savedSession, ""))
	if m.client == nil || m.persistence != nil {
		t.Fatal(m.View())
	}
	if _, err := os.Stat(m.session); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("wrote temporary cookie")
	}
	press(m, "3")
	m.settings.port = "0"
	m.settings.user = "viewer"
	m.settings.password = "private-password"
	cmd := press(m, "enter")
	if cmd == nil || m.server == nil || m.page != players {
		t.Fatal(m.View())
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	press(m, "enter")
	drive(m, press(m, "m"))
	paths, err := filepath.Glob(filepath.Join(filepath.Dir(m.session), "playlists", "*.m3u8"))
	if err != nil || len(paths) != 1 {
		t.Fatal(m.View())
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(rows) != 3 || rows[0] != "#EXTM3U" || strings.Contains(string(data), "private-password") || strings.Contains(string(data), "viewer") || strings.Contains(string(data), "ticket") {
		t.Fatal("invalid or sensitive playlist")
	}
	addr, err := url.Parse(rows[2])
	if err != nil || addr.Path != "/01 # % 中文.MKV" || addr.RawQuery != "" || addr.Fragment != "" {
		t.Fatal("missing URL escaping")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	for _, tc := range []struct {
		method string
		auth   bool
		status int
	}{
		{"GET", false, 401}, {"PUT", true, 403}, {"HEAD", true, 206}, {"GET", true, 206},
	} {
		req, _ := http.NewRequest(tc.method, addr.String(), nil)
		if tc.auth {
			req.SetBasicAuth(m.settings.user, m.settings.password)
		}
		req.Header.Set("Range", "bytes=2-3")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != tc.status {
			t.Fatalf("got %v, want %v (%v)", resp.StatusCode, tc.status, err)
		}
		if tc.method == "GET" && tc.auth && string(body) != "34" {
			t.Fatal("wrong range")
		}
	}
	press(m, "q")
	if !m.confirmQuit {
		t.Fatal("service shutdown without confirmation")
	}
	press(m, "esc")
	press(m, "3")
	press(m, "s")
	select {
	case stopped := <-done:
		m.Update(stopped)
	case <-time.After(time.Second):
		t.Fatal("server not stopped")
	}
	if m.server != nil || m.failed {
		t.Fatal(m.View())
	}
}

func TestNarrowViews(t *testing.T) {
	m, _ := uiFixture(t)
	m.client = quark.NewClient(nil, quark.Options{})
	m.name = clean("用户\x1b[33m\n" + strings.Repeat("名字", 30))
	m.browser.loaded = true
	for i := 0; i < 80; i++ {
		m.browser.items = append(m.browser.items, quark.FileItem{FileName: strings.Repeat("很长", 55) + ".mp4"})
	}
	m.browser.cursor = 79
	for _, w := range []int{40, 52, 80, 145} {
		for _, h := range []int{15, 24, 48} {
			m.Update(tea.WindowSizeMsg{Width: w, Height: h})
			for _, p := range []page{account, files, service, players} {
				m.goTo(p)
				view := m.View()
				if lipgloss.Width(view) > w || lipgloss.Height(view) > h || strings.Contains(view, "\x1b[33m") {
					t.Fatalf("overflow or control code on %d, %dx%d\n%s", p, w, h, view)
				}
				if p == files && !strings.Contains(view, "›") {
					t.Fatalf("active row invisible at %dx%d\n%s", w, h, view)
				}
			}
		}
	}
}
